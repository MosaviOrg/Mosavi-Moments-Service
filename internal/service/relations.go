package service

import (
	"errors"
	"fmt"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
)

type RelationsService struct {
	RelationsRepo *repo.RelationsRepo
	// MaxItemsPerRequest bounds one report (friend + block items together); <= 0 = the default of config.Relations
	MaxItemsPerRequest int
	// MaxPerUser bounds the relations stored for one user; <= 0 = the default of config.Relations
	MaxPerUser int
}

func NewRelationsService(relationsRepo *repo.RelationsRepo, env config.Env) *RelationsService {
	return &RelationsService{
		RelationsRepo:      relationsRepo,
		MaxItemsPerRequest: env.Relations.EffectiveMaxItemsPerRequest(),
		MaxPerUser:         env.Relations.EffectiveMaxPerUser(),
	}
}

// ReportRelations stores the reported relation records
func (s *RelationsService) ReportRelations(
	ctx *apicontext.ApiContext,
	pubkey string,
	reportReq req.ReportRelationsRequest,
) error {
	ctx.Trace()

	if pubkey == "" {
		return xerror.ErrRelationsPubkeyRequired
	}

	if reportReq.Method != "upsert" && reportReq.Method != "delete" {
		return xerror.ErrRelationsInvalidMethod
	}

	// Every reported relation is stored and later read when the friend list is built: refuse oversized reports as a
	// whole, before anything is stored
	maxItems := config.Relations{MaxItemsPerRequest: s.MaxItemsPerRequest}.EffectiveMaxItemsPerRequest()
	if n := len(reportReq.FriendRelations) + len(reportReq.BlockRelations); n > maxItems {
		log.Infof("relations report refused: %d items, max %d, pubkey=%s", n, maxItems, logmask.Pubkey(pubkey))
		return xerror.ErrRelationsTooManyItems
	}

	// The whole report runs in one transaction that holds the user's lock: the per-user limit is checked and the rows
	// are written without a concurrent report of the same user in between, and a failed report stores nothing
	err := s.RelationsRepo.WithUserLock(ctx, pubkey, func(tx *repo.RelationsRepo) error {
		if reportReq.Method == "upsert" {
			if err := s.checkMaxPerUser(ctx, tx, pubkey, reportReq); err != nil {
				return err
			}
		}

		// Process friend relations
		if err := s.processRelationItems(ctx, tx, pubkey, reportReq.FriendRelations, "friend", reportReq.Method); err != nil {
			return xerror.Wrap(xerror.ErrRelationsProcessFriendFailed, fmt.Errorf("process %d friend relations (%s) of %s: %w",
				len(reportReq.FriendRelations), reportReq.Method, logmask.Pubkey(pubkey), err))
		}

		// Process block relations
		if err := s.processRelationItems(ctx, tx, pubkey, reportReq.BlockRelations, "block", reportReq.Method); err != nil {
			return xerror.Wrap(xerror.ErrRelationsProcessBlockFailed, fmt.Errorf("process %d block relations (%s) of %s: %w",
				len(reportReq.BlockRelations), reportReq.Method, logmask.Pubkey(pubkey), err))
		}

		return nil
	})
	if err != nil {
		var xerr *xerror.Error
		if errors.As(err, &xerr) {
			return err
		}

		// Logged once with the cause by response.Error
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("relations report (%s) of %s: %w", reportReq.Method, logmask.Pubkey(pubkey), err))
	}

	log.Infof("relations reported: %s [%s] - friends:%d, blocks:%d",
		logmask.Pubkey(pubkey), reportReq.Method, len(reportReq.FriendRelations), len(reportReq.BlockRelations))
	return nil
}

// checkMaxPerUser refuses an upsert report that would store more than MaxPerUser relations for pubkey. Only pubkeys
// without a stored relation add a row (friend and block items of the same pubkey share one row); updates of stored
// relations never count. Runs inside WithUserLock, before anything of the report is written.
func (s *RelationsService) checkMaxPerUser(ctx *apicontext.ApiContext, r *repo.RelationsRepo, pubkey string, reportReq req.ReportRelationsRequest) error {
	maxPerUser := config.Relations{MaxPerUser: s.MaxPerUser}.EffectiveMaxPerUser()

	seen := make(map[string]bool, len(reportReq.FriendRelations)+len(reportReq.BlockRelations))
	targets := make([]string, 0, len(reportReq.FriendRelations)+len(reportReq.BlockRelations))
	for _, items := range [][]req.RelationItem{reportReq.FriendRelations, reportReq.BlockRelations} {
		for _, item := range items {
			if !seen[item.Pubkey] {
				seen[item.Pubkey] = true
				targets = append(targets, item.Pubkey)
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}

	stored, err := r.CountStoredRelations(ctx, pubkey)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchFindFailed, fmt.Errorf("count stored relations of %s: %w", logmask.Pubkey(pubkey), err))
	}

	// Within the limit even if every reported pubkey is new
	if stored+int64(len(targets)) <= int64(maxPerUser) {
		return nil
	}

	existing, err := r.BatchFindRelations(ctx, pubkey, targets)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchFindFailed, fmt.Errorf("find %d stored relations of %s: %w", len(targets), logmask.Pubkey(pubkey), err))
	}

	added := 0
	for _, target := range targets {
		if existing[target] == nil {
			added++
		}
	}

	if added > 0 && stored+int64(added) > int64(maxPerUser) {
		log.Infof("relations report refused: %d stored + %d new relations, max %d per user, pubkey=%s",
			stored, added, maxPerUser, logmask.Pubkey(pubkey))
		return xerror.ErrRelationsTooManyItems
	}

	return nil
}

// processRelationItems processes the relation item list
func (s *RelationsService) processRelationItems(
	ctx *apicontext.ApiContext,
	r *repo.RelationsRepo,
	pubkey string,
	items []req.RelationItem,
	relationType string,
	method string,
) error {
	if len(items) == 0 {
		return nil
	}

	if method == "delete" {
		return s.processDeleteRelations(ctx, r, pubkey, items, relationType)
	}

	return s.processUpsertRelations(ctx, r, pubkey, items, relationType)
}

// processUpsertRelations processes the upsert operation
func (s *RelationsService) processUpsertRelations(
	ctx *apicontext.ApiContext,
	r *repo.RelationsRepo,
	pubkey string,
	items []req.RelationItem,
	relationType string,
) error {
	if len(items) == 0 {
		return nil
	}

	// Extract all target_pubkey values for a batch query
	targetPubkeys := make([]string, len(items))
	for i, item := range items {
		targetPubkeys[i] = item.Pubkey
	}

	// Query the existing relation records in batch
	existingRelations, err := r.BatchFindRelations(ctx, pubkey, targetPubkeys)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchFindFailed, fmt.Errorf("find %d %s relations of %s: %w", len(targetPubkeys), relationType, logmask.Pubkey(pubkey), err))
	}

	var relationsToUpsert []*modelGorm.Relation

	for _, item := range items {
		existingRelation, exists := existingRelations[item.Pubkey]

		isNewRecord := !exists
		shouldUpdate := false

		if isNewRecord {
			shouldUpdate = true
		} else {
			// Decide by timestamp whether an update is needed
			existingTimestamp := existingRelation.UpdatedAt.Unix() * 1000
			if item.UpdatedAt > existingTimestamp {
				shouldUpdate = true
			}
		}

		if !shouldUpdate {
			continue
		}

		// Build the new relation record
		newRelation := &modelGorm.Relation{
			Pubkey:       pubkey,
			TargetPubkey: item.Pubkey,
			SyncVersion:  item.UpdatedAt,
			UpdatedAt:    time.UnixMilli(item.UpdatedAt),
		}

		// Set the corresponding fields according to the relation type
		if !isNewRecord {
			// Keep the existing fields unchanged
			newRelation.IsFriend = existingRelation.IsFriend
			newRelation.IsBlock = existingRelation.IsBlock
			newRelation.ForbiddenView = existingRelation.ForbiddenView
			newRelation.MuteMoments = existingRelation.MuteMoments
			newRelation.OnlyChat = existingRelation.OnlyChat
			newRelation.RemarkName = existingRelation.RemarkName
		}

		// Update the corresponding field according to the relation type
		switch relationType {
		case "friend":
			newRelation.IsFriend = true
		case "block":
			newRelation.IsBlock = true
		}

		relationsToUpsert = append(relationsToUpsert, newRelation)
	}

	if len(relationsToUpsert) > 0 {
		err := r.BatchUpsertRelations(ctx, relationsToUpsert)
		if err != nil {
			return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("upsert %d %s relations of %s: %w", len(relationsToUpsert), relationType, logmask.Pubkey(pubkey), err))
		}
	}

	return nil
}

// processDeleteRelations processes the delete operation - sets the corresponding relation field to false instead of deleting the record
func (s *RelationsService) processDeleteRelations(
	ctx *apicontext.ApiContext,
	r *repo.RelationsRepo,
	pubkey string,
	items []req.RelationItem,
	relationType string,
) error {
	if len(items) == 0 {
		return nil
	}

	// Extract all target_pubkey values for a batch query
	targetPubkeys := make([]string, len(items))
	for i, item := range items {
		targetPubkeys[i] = item.Pubkey
	}

	// Query the existing relation records in batch
	existingRelations, err := r.BatchFindRelations(ctx, pubkey, targetPubkeys)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchFindFailed, fmt.Errorf("find %d %s relations of %s: %w", len(targetPubkeys), relationType, logmask.Pubkey(pubkey), err))
	}

	var relationsToUpdate []*modelGorm.Relation

	for _, item := range items {
		existingRelation, exists := existingRelations[item.Pubkey]
		if !exists {
			continue // the record does not exist; skip
		}

		// Decide by timestamp whether an update is needed
		existingTimestamp := existingRelation.UpdatedAt.UnixMilli()
		if item.UpdatedAt > existingTimestamp {
			// Build the updated relation record, keeping the other fields unchanged
			updatedRelation := &modelGorm.Relation{
				ID:            existingRelation.ID,
				Pubkey:        existingRelation.Pubkey,
				TargetPubkey:  existingRelation.TargetPubkey,
				IsFriend:      existingRelation.IsFriend,
				IsBlock:       existingRelation.IsBlock,
				ForbiddenView: existingRelation.ForbiddenView,
				MuteMoments:   existingRelation.MuteMoments,
				OnlyChat:      existingRelation.OnlyChat,
				RemarkName:    existingRelation.RemarkName,
				SyncVersion:   item.UpdatedAt,
				UpdatedAt:     time.UnixMilli(item.UpdatedAt),
			}

			// Set the corresponding field to false according to the relation type
			switch relationType {
			case "friend":
				updatedRelation.IsFriend = false
			case "block":
				updatedRelation.IsBlock = false
			}

			relationsToUpdate = append(relationsToUpdate, updatedRelation)
		}
	}

	if len(relationsToUpdate) > 0 {
		err := r.BatchUpsertRelations(ctx, relationsToUpdate)
		if err != nil {
			return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("remove %d %s relations of %s: %w", len(relationsToUpdate), relationType, logmask.Pubkey(pubkey), err))
		}
	}

	return nil
}

// GetFriendsList gets the friend list
func (s *RelationsService) GetFriendsList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]req.FriendLiteItem, int64, error) {
	ctx.Trace()

	relations, total, err := s.RelationsRepo.GetFriendsList(ctx, pubkey, offset, limit)
	if err != nil {
		return nil, 0, xerror.Wrap(xerror.ErrRelationsGetFriendsFailed, fmt.Errorf("get friend list of %s: %w", logmask.Pubkey(pubkey), err))
	}

	friends := make([]req.FriendLiteItem, len(relations))
	for i, relation := range relations {
		friends[i] = req.FriendLiteItem{
			FriendId: relation.ID,
			Pubkey:   relation.TargetPubkey,
		}
	}

	return friends, total, nil
}

// GetForbiddenViewList gets the forbidden-view list
func (s *RelationsService) GetForbiddenViewList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]req.FriendLiteItem, int64, error) {
	ctx.Trace()

	relations, total, err := s.RelationsRepo.GetForbiddenViewList(ctx, pubkey, offset, limit)
	if err != nil {
		return nil, 0, xerror.Wrap(xerror.ErrRelationsGetForbiddenFailed, fmt.Errorf("get forbidden-view list of %s: %w", logmask.Pubkey(pubkey), err))
	}

	friends := make([]req.FriendLiteItem, len(relations))
	for i, relation := range relations {
		friends[i] = req.FriendLiteItem{
			FriendId: relation.ID,
			Pubkey:   relation.TargetPubkey,
		}
	}

	return friends, total, nil
}

// GetMuteList gets the mute list
func (s *RelationsService) GetMuteList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]req.FriendLiteItem, int64, error) {
	ctx.Trace()

	relations, total, err := s.RelationsRepo.GetMuteList(ctx, pubkey, offset, limit)
	if err != nil {
		return nil, 0, xerror.Wrap(xerror.ErrRelationsGetMuteFailed, fmt.Errorf("get mute list of %s: %w", logmask.Pubkey(pubkey), err))
	}

	friends := make([]req.FriendLiteItem, len(relations))
	for i, relation := range relations {
		friends[i] = req.FriendLiteItem{
			FriendId: relation.ID,
			Pubkey:   relation.TargetPubkey,
		}
	}

	return friends, total, nil
}

// GetOnlyChatList gets the chat-only list
func (s *RelationsService) GetOnlyChatList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]req.FriendLiteItem, int64, error) {
	ctx.Trace()

	relations, total, err := s.RelationsRepo.GetOnlyChatList(ctx, pubkey, offset, limit)
	if err != nil {
		return nil, 0, xerror.Wrap(xerror.ErrRelationsGetOnlyChatFailed, fmt.Errorf("get chat-only list of %s: %w", logmask.Pubkey(pubkey), err))
	}

	friends := make([]req.FriendLiteItem, len(relations))
	for i, relation := range relations {
		friends[i] = req.FriendLiteItem{
			FriendId: relation.ID,
			Pubkey:   relation.TargetPubkey,
		}
	}

	return friends, total, nil
}

// AddToForbiddenViewList adds to the forbidden-view list in batch
func (s *RelationsService) AddToForbiddenViewList(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) error {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return nil
	}

	var relationsToUpsert []*modelGorm.Relation
	for _, targetPubkey := range targetPubkeys {
		relation := &modelGorm.Relation{
			Pubkey:        pubkey,
			TargetPubkey:  targetPubkey,
			ForbiddenView: true,
		}
		relationsToUpsert = append(relationsToUpsert, relation)
	}

	err := s.RelationsRepo.BatchUpsertRelations(ctx, relationsToUpsert)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("upsert %d relations of %s: %w", len(relationsToUpsert), logmask.Pubkey(pubkey), err))
	}
	return nil
}

// RemoveFromForbiddenViewList removes from the forbidden-view list
func (s *RelationsService) RemoveFromForbiddenViewList(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) error {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return nil
	}

	err := s.RelationsRepo.UpdateRelationField(ctx, pubkey, targetPubkeys, "forbidden_view", false)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("clear forbidden_view of %d relations of %s: %w", len(targetPubkeys), logmask.Pubkey(pubkey), err))
	}
	return nil
}

// AddToMuteList adds to the mute list in batch
func (s *RelationsService) AddToMuteList(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) error {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return nil
	}

	var relationsToUpsert []*modelGorm.Relation
	for _, targetPubkey := range targetPubkeys {
		relation := &modelGorm.Relation{
			Pubkey:       pubkey,
			TargetPubkey: targetPubkey,
			MuteMoments:  true,
		}
		relationsToUpsert = append(relationsToUpsert, relation)
	}

	err := s.RelationsRepo.BatchUpsertRelations(ctx, relationsToUpsert)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("upsert %d relations of %s: %w", len(relationsToUpsert), logmask.Pubkey(pubkey), err))
	}
	return nil
}

// RemoveFromMuteList removes from the mute list
func (s *RelationsService) RemoveFromMuteList(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) error {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return nil
	}

	err := s.RelationsRepo.UpdateRelationField(ctx, pubkey, targetPubkeys, "mute_moments", false)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("clear mute_moments of %d relations of %s: %w", len(targetPubkeys), logmask.Pubkey(pubkey), err))
	}
	return nil
}

// AddToOnlyChatList adds to the chat-only list in batch
func (s *RelationsService) AddToOnlyChatList(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) error {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return nil
	}

	var relationsToUpsert []*modelGorm.Relation
	for _, targetPubkey := range targetPubkeys {
		relation := &modelGorm.Relation{
			Pubkey:       pubkey,
			TargetPubkey: targetPubkey,
			OnlyChat:     true,
		}
		relationsToUpsert = append(relationsToUpsert, relation)
	}

	err := s.RelationsRepo.BatchUpsertRelations(ctx, relationsToUpsert)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("upsert %d relations of %s: %w", len(relationsToUpsert), logmask.Pubkey(pubkey), err))
	}
	return nil
}

// RemoveFromOnlyChatList removes from the chat-only list
func (s *RelationsService) RemoveFromOnlyChatList(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) error {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return nil
	}

	err := s.RelationsRepo.UpdateRelationField(ctx, pubkey, targetPubkeys, "only_chat", false)
	if err != nil {
		return xerror.Wrap(xerror.ErrRelationsBatchUpsertFailed, fmt.Errorf("clear only_chat of %d relations of %s: %w", len(targetPubkeys), logmask.Pubkey(pubkey), err))
	}
	return nil
}

// InteractionCheck checks the permission to interact with a post
func (s *RelationsService) InteractionCheck(ctx *apicontext.ApiContext, pubkey, authorPubkey string) (bool, error) {
	ctx.Trace()

	// Interacting with oneself is always allowed
	if pubkey == authorPubkey {
		return true, nil
	}

	// Query the relation information
	relation, err := s.RelationsRepo.FindRelation(ctx, pubkey, authorPubkey)
	if err != nil {
		// Logged once by the caller, which handles the error
		return false, xerror.Wrap(xerror.ErrRelationsFoundFailed, fmt.Errorf("get relation of %s to %s: %w", logmask.Pubkey(pubkey), logmask.Pubkey(authorPubkey), err))
	}
	// The other party is not your friend / you blocked the other party
	if relation == nil || !relation.IsFriend || relation.IsBlock {
		return false, nil
	}

	// Check the other party's relation information
	reverseRelation, err := s.RelationsRepo.FindRelation(ctx, authorPubkey, pubkey)
	if err != nil {
		return false, xerror.Wrap(xerror.ErrRelationsFoundFailed, fmt.Errorf("get relation of %s to %s: %w", logmask.Pubkey(authorPubkey), logmask.Pubkey(pubkey), err))
	}
	// You are not the other party's friend / the other party blocked you
	if reverseRelation == nil || !reverseRelation.IsFriend || reverseRelation.IsBlock {
		return false, nil
	}

	return true, nil
}
