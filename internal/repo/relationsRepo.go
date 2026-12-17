package repo

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type RelationsRepo struct {
	Client *infra.MomentsClient
	// MaxPerUser is Relations.MaxPerUser: the mutual-friend list reads at most this many friend relations of a user
	// (<= 0 = config.DefaultMaxRelationsPerUser)
	MaxPerUser int
}

func NewRelationsRepo(client *infra.MomentsClient, env config.Env) *RelationsRepo {
	return &RelationsRepo{Client: client, MaxPerUser: env.Relations.EffectiveMaxPerUser()}
}

// FindRelation finds a relation record by pubkey and target_pubkey
func (r *RelationsRepo) FindRelation(ctx *apicontext.ApiContext, pubkey, targetPubkey string) (*modelGorm.Relation, error) {
	ctx.Trace()

	var relation modelGorm.Relation
	err := r.Client.DB.WithContext(ctx.Context).
		Where("pubkey = ? AND target_pubkey = ?", pubkey, targetPubkey).
		First(&relation).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &relation, nil
}

// BatchFindRelations finds relation records in batch
func (r *RelationsRepo) BatchFindRelations(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string) (map[string]*modelGorm.Relation, error) {
	ctx.Trace()

	if len(targetPubkeys) == 0 {
		return make(map[string]*modelGorm.Relation), nil
	}

	// Convert to a map for fast lookup
	relationMap := make(map[string]*modelGorm.Relation, len(targetPubkeys))

	// In chunks: PostgreSQL accepts at most 65535 bind parameters per statement
	for start := 0; start < len(targetPubkeys); start += batchFindChunk {
		var relations []modelGorm.Relation
		err := r.Client.DB.WithContext(ctx.Context).
			Where("pubkey = ? AND target_pubkey IN ?", pubkey, targetPubkeys[start:min(start+batchFindChunk, len(targetPubkeys))]).
			Find(&relations).Error
		if err != nil {
			return nil, err
		}

		for i := range relations {
			relationMap[relations[i].TargetPubkey] = &relations[i]
		}
	}

	return relationMap, nil
}

// batchFindChunk bounds the IN list of one BatchFindRelations query
const batchFindChunk = 5000

// CreateRelation creates a relation record
func (r *RelationsRepo) CreateRelation(ctx *apicontext.ApiContext, relation *modelGorm.Relation) error {
	ctx.Trace()
	return r.Client.DB.WithContext(ctx.Context).Create(relation).Error
}

// UpsertRelation creates or updates a relation record
func (r *RelationsRepo) UpsertRelation(ctx *apicontext.ApiContext, relation *modelGorm.Relation) error {
	ctx.Trace()

	return r.Client.DB.WithContext(ctx.Context).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "pubkey"}, {Name: "target_pubkey"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"is_friend", "is_block", "forbidden_view",
				"mute_moments", "only_chat", "remark_name",
				"sync_version", "updated_at", "deleted_at"}),
		}).
		Create(relation).Error
}

// SoftDeleteRelation soft-deletes a relation record
func (r *RelationsRepo) SoftDeleteRelation(ctx *apicontext.ApiContext, id int64) error {
	ctx.Trace()
	return r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("id = ?", id).
		Update("deleted_at", time.Now()).Error
}

// GetFriendsList returns the user's mutual friends: the relations of pubkey with is_friend set and is_block not set
// whose target has the same kind of relation back to pubkey. limit == 0 returns all of them, otherwise the page
// [offset, offset+limit); total is the number of mutual friends in both cases. The list is ordered by target pubkey.
//
// One SQL statement computes the list (mutualFriendsSQL). It reads at most MaxPerUser of the user's friend relations
// (Relations.MaxPerUser, the same limit the report path enforces), so neither the rows it reads nor the rows it returns
// grow beyond that limit, whatever was reported.
func (r *RelationsRepo) GetFriendsList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]modelGorm.Relation, int64, error) {
	ctx.Trace()

	table, ok := infra.RelationsShardTable(pubkey)
	if !ok {
		return nil, 0, nil // a pubkey that maps to no shard has no stored relations
	}

	var relations []modelGorm.Relation
	// The statement names the shard tables itself, so the sharding plugin leaves it unchanged
	err := r.Client.DB.WithContext(ctx.Context).
		Raw(fmt.Sprintf(mutualFriendsSQL, table), pubkey, r.maxPerUser()).
		Scan(&relations).Error
	if err != nil {
		return nil, 0, err
	}

	total := int64(len(relations))
	if limit == 0 {
		return relations, total, nil
	}

	// Apply pagination to the bounded result
	if offset >= len(relations) {
		return nil, total, nil
	}

	return relations[offset:min(offset+limit, len(relations))], total, nil
}

// mutualFriendsSQL computes the mutual-friend list of $1 in one statement (%s = the shard table of $1, $2 = MaxPerUser).
// The inner query reads at most $2 friend relations of $1 (ordered by target pubkey, through the unique (pubkey,
// target_pubkey) index). The reverse relation of target T lives in the shard of T's first character, so EXISTS has one
// branch per shard table; the first-character test of each branch only depends on the outer row, so PostgreSQL
// evaluates it before touching the branch's table (a "One-Time Filter") and runs a single index lookup on the unique
// (pubkey, target_pubkey) index of the right shard. A reverse row always belongs to an authenticated (hex) pubkey, so
// the ASCII first-character test finds every possible match.
var mutualFriendsSQL = func() string {
	branches := make([]string, 0, len(infra.RelationsShards()))
	for _, shard := range infra.RelationsShards() {
		chars := make([]string, len(shard.FirstChars))
		for i, c := range shard.FirstChars {
			chars[i] = "'" + c + "'" // fixed shard characters [0-9a-zA-Z], never user input
		}
		branches = append(branches, fmt.Sprintf(
			"SELECT 1 FROM %s b WHERE left(a.target_pubkey, 1) IN (%s) AND b.pubkey = a.target_pubkey"+
				" AND b.target_pubkey = a.pubkey AND b.is_friend AND NOT b.is_block AND b.deleted_at IS NULL",
			shard.Table, strings.Join(chars, ", ")))
	}

	return "SELECT a.* FROM (SELECT * FROM %s WHERE pubkey = ? AND is_friend AND NOT is_block AND deleted_at IS NULL" +
		" ORDER BY target_pubkey LIMIT ?) a WHERE EXISTS (" +
		strings.ReplaceAll(strings.Join(branches, " UNION ALL "), "%", "%%") +
		") ORDER BY a.target_pubkey"
}()

// maxPerUser returns Relations.MaxPerUser in effect for this repository
func (r *RelationsRepo) maxPerUser() int {
	return config.Relations{MaxPerUser: r.MaxPerUser}.EffectiveMaxPerUser()
}

// CountStoredRelations counts the relations stored for pubkey (soft-deleted rows excluded), the number limited by
// Relations.MaxPerUser.
func (r *RelationsRepo) CountStoredRelations(ctx *apicontext.ApiContext, pubkey string) (int64, error) {
	ctx.Trace()

	var n int64
	err := r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("pubkey = ?", pubkey).
		Count(&n).Error

	return n, err
}

// WithUserLock runs fn in one transaction that holds a lock on pubkey's relations (a PostgreSQL advisory lock released
// at the end of the transaction), so that reports of the same user run one after the other: a limit checked inside fn
// cannot be exceeded by a concurrent report. fn gets a repository bound to the transaction and must use only that one.
func (r *RelationsRepo) WithUserLock(ctx *apicontext.ApiContext, pubkey string, fn func(tx *RelationsRepo) error) error {
	ctx.Trace()

	return r.Client.DB.WithContext(ctx.Context).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", relationsLockPrefix+pubkey).Error; err != nil {
			return err
		}

		// Transactions of the repository methods called by fn join this one: the sharding plugin's dialector has no
		// savepoints, and an error of fn rolls back the whole transaction anyway
		inner := tx.Session(&gorm.Session{DisableNestedTransaction: true})

		return fn(&RelationsRepo{Client: &infra.MomentsClient{DB: inner, TableRouter: r.Client.TableRouter}, MaxPerUser: r.MaxPerUser})
	})
}

// relationsLockPrefix namespaces the advisory lock keys of WithUserLock
const relationsLockPrefix = "moments.relations:"

// GetForbiddenViewList gets the forbidden-view list
func (r *RelationsRepo) GetForbiddenViewList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]modelGorm.Relation, int64, error) {
	ctx.Trace()

	var relations []modelGorm.Relation
	var total int64

	err := r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("pubkey = ? AND forbidden_view = ? AND deleted_at IS NULL",
			pubkey, true).
		Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	err = r.Client.DB.WithContext(ctx.Context).
		Where("pubkey = ? AND forbidden_view = ? AND deleted_at IS NULL",
			pubkey, true).
		Offset(offset).Limit(limit).
		Find(&relations).Error

	return relations, total, err
}

// GetMuteList gets the mute list
func (r *RelationsRepo) GetMuteList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]modelGorm.Relation, int64, error) {
	ctx.Trace()

	var relations []modelGorm.Relation
	var total int64

	err := r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("pubkey = ? AND mute_moments = ? AND deleted_at IS NULL",
			pubkey, true).
		Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	err = r.Client.DB.WithContext(ctx.Context).
		Where("pubkey = ? AND mute_moments = ? AND deleted_at IS NULL",
			pubkey, true).
		Offset(offset).Limit(limit).
		Find(&relations).Error

	return relations, total, err
}

// GetOnlyChatList gets the chat-only list
func (r *RelationsRepo) GetOnlyChatList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]modelGorm.Relation, int64, error) {
	ctx.Trace()

	var relations []modelGorm.Relation
	var total int64

	err := r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("pubkey = ? AND only_chat = ? AND deleted_at IS NULL",
			pubkey, true).
		Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	err = r.Client.DB.WithContext(ctx.Context).
		Where("pubkey = ? AND only_chat = ? AND deleted_at IS NULL",
			pubkey, true).
		Offset(offset).Limit(limit).
		Find(&relations).Error

	return relations, total, err
}

// BatchUpsertRelations updates or inserts relation records in batch (transactional; inside WithUserLock it is part of
// the caller's transaction)
func (r *RelationsRepo) BatchUpsertRelations(ctx *apicontext.ApiContext, relations []*modelGorm.Relation) error {
	ctx.Trace()

	if len(relations) == 0 {
		return nil
	}

	return r.Client.DB.WithContext(ctx.Context).Transaction(func(tx *gorm.DB) error {
		for _, relation := range relations {
			err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "pubkey"}, {Name: "target_pubkey"}},
				DoUpdates: clause.AssignmentColumns([]string{
					"is_friend", "is_block", "forbidden_view",
					"mute_moments", "only_chat", "remark_name",
					"sync_version", "updated_at", "deleted_at"}),
			}).Create(relation).Error
			if err != nil {
				return err
			}
		}

		return nil
	})
}

// BatchSoftDeleteRelations soft-deletes relation records in batch (transactional)
func (r *RelationsRepo) BatchSoftDeleteRelations(ctx *apicontext.ApiContext, ids []int64) error {
	ctx.Trace()

	if len(ids) == 0 {
		return nil
	}

	return r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("id IN ?", ids).
		Update("deleted_at", time.Now()).Error
}

// UpdateRelationField updates a specific field of a relation record
func (r *RelationsRepo) UpdateRelationField(ctx *apicontext.ApiContext, pubkey string, targetPubkeys []string, field string, value interface{}) error {
	ctx.Trace()

	return r.Client.DB.WithContext(ctx.Context).
		Model(&modelGorm.Relation{}).
		Where("pubkey = ? AND target_pubkey IN ?", pubkey, targetPubkeys).
		Update(field, value).Error
}
