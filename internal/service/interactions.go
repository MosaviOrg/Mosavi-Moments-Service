package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"gorm.io/gorm"
)

// interactionsPostsStore is the part of repo.PostsRepo used by InteractionsService (an interface so that tests can run
// without a database).
type interactionsPostsStore interface {
	GetPostByID(ctx context.Context, postID string) (*modelGorm.Post, error)
	CheckEventExistsByKind(ctx context.Context, eventID string, kind int) (bool, error)
	CheckLikeExists(ctx context.Context, eventID string, pubkey string) (bool, error)
	CreateComment(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post) error
	CreateLike(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post) error
	CreateReply(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post, parentPost *modelGorm.PostInteraction) error
	GetInteractionByID(ctx context.Context, interactionID string) (*modelGorm.PostInteraction, error)
	GetInteractionByIDIncludeDeleted(ctx context.Context, interactionID string) (*modelGorm.PostInteraction, error)
	GetInteractionsByEventIDs(ctx context.Context, eventIDs []string) ([]modelGorm.PostInteraction, error)
	GetLikeInteraction(ctx context.Context, eventID string, pubkey string) (*modelGorm.PostInteraction, error)
	GetPostInteractionsPaginated(ctx context.Context, postID string, limit int32, cursor string, direction string, interactionType string) (*modelGorm.PaginatedInteractionsResult, error)
	MarkInteractionAsDeleted(ctx context.Context, interactionID string, pubkey string, deleteTime int64) (*modelGorm.PostInteraction, error)
}

// interactionsRelations is the part of RelationsService used by InteractionsService.
type interactionsRelations interface {
	InteractionCheck(ctx *apicontext.ApiContext, pubkey, authorPubkey string) (bool, error)
	GetFriendsList(ctx *apicontext.ApiContext, pubkey string, offset, limit int) ([]req.FriendLiteItem, int64, error)
}

type InteractionsService struct {
	postsRepo        interactionsPostsStore
	relationsService interactionsRelations
	notifyService    *NotifyService
	entryPointRepo   *repo.EntryPointRepo
	mediaRevoker     *MediaRevoker
	postView         *PostViewService
}

func NewInteractionsService(
	postsRepo *repo.PostsRepo,
	relationsService *RelationsService,
	notifyService *NotifyService,
	entryPointRepo *repo.EntryPointRepo,
	mediaRevoker *MediaRevoker,
	postView *PostViewService,
) *InteractionsService {
	return &InteractionsService{
		postsRepo:        postsRepo,
		relationsService: relationsService,
		notifyService:    notifyService,
		entryPointRepo:   entryPointRepo,
		mediaRevoker:     mediaRevoker,
		postView:         postView,
	}
}

// CreatePostInteraction creates an interaction on a post (like / comment)
func (s *InteractionsService) CreatePostInteraction(ctx context.Context, event *req.NostrEvent, rootPostID string, visitorPubkey string) (*res.InteractionCreateData, error) {
	eventID := event.ID
	apiCtx := apicontext.New()
	log.Debugf("processing interaction %s (kind: %d) for post %s", eventID, event.Kind, rootPostID)

	// 0. Verify that the target post exists
	rootPost, err := s.postsRepo.GetPostByID(ctx, rootPostID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("target post %s: %w", rootPostID, err))
		}
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get target post %s: %w", rootPostID, err))
	}

	// 0.1 View permission of the post: a post the visitor may not see cannot be liked or commented on either; in enforce
	// mode it is answered like a missing post
	if err := s.postView.GuardPost(apiCtx, rootPost, visitorPubkey, "interaction-create"); err != nil {
		return nil, err
	}

	// 1. Check the interaction permission: a user can only interact with posts of users who are mutual friends
	canInteract, err := s.relationsService.InteractionCheck(apiCtx, visitorPubkey, rootPost.AuthorPubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check interaction permission of %s on post %s: %w",
			logmask.Pubkey(visitorPubkey), rootPostID, err))
	}
	if !canInteract {
		log.Infof("interaction refused: user %s may not interact with post %s (author %s)",
			logmask.Pubkey(visitorPubkey), rootPostID, logmask.Pubkey(rootPost.AuthorPubkey))
		return nil, xerror.ErrInteractionsPermissionDenied
	}

	// 2. Idempotency check: check whether the interaction event has already been processed
	interactionExists, err := s.postsRepo.CheckEventExistsByKind(ctx, eventID, event.Kind)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check event %s exists: %w", eventID, err))
	}

	if interactionExists {
		log.Debugf("interaction event %s already submitted, answering with the stored interaction", eventID)
		return s.handleExistingInteraction(ctx, eventID, rootPostID)
	}

	// 3. Check the re-interaction-after-deletion scenario
	deletedInteraction, err := s.postsRepo.GetInteractionByIDIncludeDeleted(ctx, eventID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check deleted interaction %s: %w", eventID, err))
	}

	if deletedInteraction != nil && deletedInteraction.DeletedAt != nil {
		// Scenario: delete first, interact later; return success but do not create (the deleted state is kept)
		log.Debugf("interaction %s was deleted before, answering success without creating it", eventID)
		return &res.InteractionCreateData{}, nil
	}

	// 4. Process according to the interaction type
	var interaction *modelGorm.PostInteraction
	switch event.Kind {
	case 3002: // comment
		interaction, err = s.createComment(ctx, event, rootPost, rootPostID)
		s.notifyService.ProcessNotification(apiCtx, interaction, rootPost, constant.NotificationInsert)
	case 3003: // like
		interaction, err = s.createLike(ctx, event, rootPost, rootPostID)
		s.notifyService.ProcessNotification(apiCtx, interaction, rootPost, constant.NotificationInsert)
	default:
		return nil, xerror.ErrInteractionsInvalidEventKind
	}

	if err != nil {
		// Answered and logged once by the caller: the code of an *xerror.Error, otherwise an internal error
		return nil, fmt.Errorf("create interaction %s on post %s: %w", eventID, rootPostID, err)
	}

	log.Infof("interaction created: id=%s, kind=%d, post=%s, author=%s", eventID, event.Kind, rootPostID, logmask.Pubkey(event.Pubkey))
	return s.buildInteractionCreateResponse(interaction, rootPostID), nil
}

// CreateReplyInteraction creates a reply to a comment
func (s *InteractionsService) CreateReplyInteraction(ctx context.Context, event *req.NostrEvent, rootPostID string, replyID string, visitorPubkey string) (*res.InteractionCreateData, error) {
	eventID := event.ID
	apiCtx := apicontext.New()

	log.Debugf("processing reply %s for post %s, replying to %s", eventID, rootPostID, replyID)

	// 0. Verify that the target post exists
	rootPost, err := s.postsRepo.GetPostByID(ctx, rootPostID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("target post %s: %w", rootPostID, err))
		}
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get target post %s: %w", rootPostID, err))
	}

	// 0.1. Verify that replyID exists in event.Tags
	// Example of the event.Tags format: [["e","<root-event-id>","root"],["e","<reply-event-id>","reply"],["p","<pubkey>","reply"]]
	replyIDFound := false
	for _, tag := range event.Tags {
		// Find the tag that starts with "e" and ends with "reply"
		if len(tag) >= 3 && tag[0] == "e" && tag[len(tag)-1] == "reply" {
			// Extract the eventID (the second element) and compare it with replyID
			if len(tag) >= 2 && tag[1] == replyID {
				replyIDFound = true
				break
			}
		}
	}

	if !replyIDFound {
		return nil, xerror.Wrap(xerror.ErrInteractionsReplyIdNotInTags,
			fmt.Errorf("reply id %s not found in the 'e' tags marked 'reply' of event %s", replyID, eventID))
	}

	// 0.2 View permission of the post: a post the visitor may not see cannot be replied to either; in enforce mode it is
	// answered like a missing post
	if err := s.postView.GuardPost(apiCtx, rootPost, visitorPubkey, "reply-create"); err != nil {
		return nil, err
	}

	// 1. Permission check: verify the friend relation between the visitor and the post author
	canAccess, err := s.relationsService.InteractionCheck(apiCtx, visitorPubkey, rootPost.AuthorPubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check reply permission of %s on post %s (author %s): %w",
			logmask.Pubkey(visitorPubkey), rootPostID, logmask.Pubkey(rootPost.AuthorPubkey), err))
	}

	if !canAccess {
		log.Infof("reply refused: user %s may not reply on post %s (author %s)",
			logmask.Pubkey(visitorPubkey), rootPostID, logmask.Pubkey(rootPost.AuthorPubkey))
		return nil, xerror.ErrInteractionsPermissionDenied
	}

	// 2. Verify that the interaction being replied to exists
	parentInteraction, err := s.postsRepo.GetInteractionByID(ctx, replyID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, xerror.Wrap(xerror.ErrInteractionsNotFound, fmt.Errorf("parent interaction %s: %w", replyID, err))
		}
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get parent interaction %s: %w", replyID, err))
	}

	// 2.1 Permission check: verify the friend relation between the visitor and the user being replied to
	canAccess1, err := s.relationsService.InteractionCheck(apiCtx, visitorPubkey, parentInteraction.AuthorPubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check reply permission of %s on interaction %s (author %s): %w",
			logmask.Pubkey(visitorPubkey), replyID, logmask.Pubkey(parentInteraction.AuthorPubkey), err))
	}

	if !canAccess1 {
		log.Infof("reply refused: user %s may not reply to interaction %s (author %s) on post %s",
			logmask.Pubkey(visitorPubkey), replyID, logmask.Pubkey(parentInteraction.AuthorPubkey), rootPostID)
		return nil, xerror.ErrInteractionsPermissionDenied
	}

	// 3. Idempotency check: check whether the interaction event has already been processed
	interactionExists, err := s.postsRepo.CheckEventExistsByKind(ctx, eventID, event.Kind)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check event %s exists: %w", eventID, err))
	}

	if interactionExists {
		log.Debugf("reply event %s already submitted, answering with the stored interaction", eventID)
		return s.handleExistingInteraction(ctx, eventID, rootPostID)
	}

	// 4. Check the re-interaction-after-deletion scenario
	deletedInteraction, err := s.postsRepo.GetInteractionByIDIncludeDeleted(ctx, eventID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check deleted interaction %s: %w", eventID, err))
	}

	if deletedInteraction != nil && deletedInteraction.DeletedAt != nil {
		// Scenario: delete first, interact later; return success but do not create (the deleted state is kept)
		log.Debugf("interaction %s was deleted before, answering success without creating it", eventID)
		return &res.InteractionCreateData{}, nil
	}

	// 5. Verify that the interaction being replied to belongs to the same root post
	if parentInteraction.RootPostID != rootPostID {
		return nil, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat,
			fmt.Errorf("parent interaction %s belongs to post %s, not %s", replyID, parentInteraction.RootPostID, rootPostID))
	}

	// 6. Create the reply (a reply can only be of the comment type)
	if event.Kind != 3002 {
		return nil, xerror.ErrInteractionsInvalidEventKind
	}

	// Validate the comment content
	if event.Content == "" {
		return nil, xerror.ErrInteractionsInvalidRequestFormat
	}

	// Call the repo layer to create the reply
	// Errors are answered and logged once by the caller: the code of an *xerror.Error, otherwise an internal error
	err = s.postsRepo.CreateReply(ctx, event, rootPost, parentInteraction)
	if err != nil {
		return nil, fmt.Errorf("create reply %s on post %s: %w", eventID, rootPostID, err)
	}

	// Get the created reply record
	interaction, err := s.postsRepo.GetInteractionByID(ctx, eventID)
	if err != nil {
		return nil, fmt.Errorf("get created reply %s: %w", eventID, err)
	}

	// Reusing an own v1 file that was revoked earlier in a reply lifts the revocation (no-op while the switch is off)
	s.mediaRevoker.OnMediaPublished(ctx, interaction.AuthorPubkey, interaction.MediaList)

	s.notifyService.ProcessNotification(apiCtx, interaction, rootPost, constant.NotificationInsert)

	log.Infof("reply created: id=%s, post=%s, parent=%s, author=%s", eventID, rootPostID, replyID, logmask.Pubkey(interaction.AuthorPubkey))
	return s.buildReplyInteractionCreateResponse(interaction, rootPostID, parentInteraction.AuthorPubkey), nil
}

// DeleteInteraction deletes an interaction (removes a like / deletes a comment)
func (s *InteractionsService) DeleteInteraction(ctx context.Context, interactionID string, pubkey string) error {
	log.Debugf("deleting interaction %s by pubkey %s", interactionID, logmask.Pubkey(pubkey))

	// 1. Get the interaction record (check that it exists and is not deleted)
	interaction, err := s.postsRepo.GetInteractionByID(ctx, interactionID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Duplicate delete request; return success directly
			log.Debugf("interaction %s not found, delete treated as done", interactionID)
			return nil
		}
		return xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get interaction %s: %w", interactionID, err))
	}

	// 2. Verify the delete permission (only the interaction author can delete)
	if interaction.AuthorPubkey != pubkey {
		log.Infof("interaction delete refused: %s is not the author of interaction %s (author %s)",
			logmask.Pubkey(pubkey), interactionID, logmask.Pubkey(interaction.AuthorPubkey))
		return xerror.ErrInteractionsDeletePermissionDenied
	}

	// 3. Perform the delete: update the deleted_at field of the interactions table
	now := time.Now().UnixMilli()
	updatedInteraction, err := s.postsRepo.MarkInteractionAsDeleted(ctx, interactionID, pubkey, now)
	if err != nil {
		return xerror.Wrap(xerror.ErrInteractionsDeleteFailed, fmt.Errorf("mark interaction %s deleted: %w", interactionID, err))
	}

	// 4. Verify that the target post exists
	rootPost, err := s.postsRepo.GetPostByID(ctx, interaction.RootPostID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("target post %s of deleted interaction %s: %w",
				interaction.RootPostID, interactionID, err))
		}
		return xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get target post %s of deleted interaction %s: %w",
			interaction.RootPostID, interactionID, err))
	}

	apiCtx := apicontext.New()
	s.notifyService.ProcessNotification(apiCtx, updatedInteraction, rootPost, constant.NotificationDelete)

	log.Infof("interaction deleted: id=%s, type=%s, post=%s, author=%s", interactionID, interaction.Type, interaction.RootPostID, logmask.Pubkey(pubkey))
	return nil
}

// createComment creates a comment
func (s *InteractionsService) createComment(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post, rootPostID string) (*modelGorm.PostInteraction, error) {
	// Validate the comment content
	if event.Content == "" {
		return nil, xerror.ErrInteractionsInvalidRequestFormat
	}

	// Call the repo layer to create the comment
	err := s.postsRepo.CreateComment(ctx, event, rootPost)
	if err != nil {
		return nil, err
	}

	// Get the created comment
	interaction, err := s.postsRepo.GetInteractionByID(ctx, event.ID)
	if err != nil {
		return nil, err
	}

	// Reusing an own v1 file that was revoked earlier in a comment lifts the revocation (no-op while the switch is off)
	s.mediaRevoker.OnMediaPublished(ctx, interaction.AuthorPubkey, interaction.MediaList)

	return interaction, nil
}

// createLike creates a like
func (s *InteractionsService) createLike(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post, rootPostID string) (*modelGorm.PostInteraction, error) {
	// Check whether the user has already liked (prevents duplicate likes)
	exists, err := s.postsRepo.CheckLikeExists(ctx, event.ID, event.Pubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check like %s exists: %w", event.ID, err))
	}

	if exists {
		log.Debugf("user %s already liked post %s, answering with the stored like", logmask.Pubkey(event.Pubkey), rootPostID)
		// Return the existing like record
		interaction, err := s.postsRepo.GetLikeInteraction(ctx, event.ID, event.Pubkey)
		if err != nil {
			return nil, err
		}
		return interaction, nil
	}

	// Call the repo layer to create the like
	err = s.postsRepo.CreateLike(ctx, event, rootPost)
	if err != nil {
		return nil, err
	}

	// Get the created like record
	interaction, err := s.postsRepo.GetInteractionByID(ctx, event.ID)
	if err != nil {
		return nil, err
	}

	return interaction, nil
}

// handleExistingInteraction handles an already existing interaction
func (s *InteractionsService) handleExistingInteraction(ctx context.Context, eventID string, postID string) (*res.InteractionCreateData, error) {
	interaction, err := s.postsRepo.GetInteractionByIDIncludeDeleted(ctx, eventID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get existing interaction %s: %w", eventID, err))
	}
	if interaction == nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("inconsistent data: event %s exists but its interaction does not", eventID))
	}

	// If the interaction is deleted, return an empty response
	if interaction.DeletedAt != nil {
		log.Debugf("interaction %s is deleted, answering an empty response", eventID)
		return &res.InteractionCreateData{}, nil
	}

	return s.buildInteractionCreateResponse(interaction, postID), nil
}

// buildInteractionCreateResponse builds the interaction creation response
func (s *InteractionsService) buildInteractionCreateResponse(interaction *modelGorm.PostInteraction, rootPostID string) *res.InteractionCreateData {
	content := ""
	if interaction.Content != nil {
		content = *interaction.Content
	}

	response := &res.InteractionCreateData{
		PostID:       rootPostID,
		AuthorPubkey: interaction.AuthorPubkey,
		Content:      content,
		MediaList:    convertMediaListToResponse(interaction.MediaList),
		PublishedAt:  interaction.InteractedAt,
	}

	// Set the corresponding ID field according to the interaction type
	switch interaction.Type {
	case constants.InteractionTypeLike: // kind=3003 returns likeId
		response.LikeId = interaction.EventID
	case constants.InteractionTypeComment: // kind=3002 returns replyId
		response.ReplyId = interaction.EventID
	}

	return response
}

// buildReplyInteractionCreateResponse builds the response of a reply to a comment (including the public key of the user replied to)
func (s *InteractionsService) buildReplyInteractionCreateResponse(interaction *modelGorm.PostInteraction, rootPostID string, replyToPubkey string) *res.InteractionCreateData {
	content := ""
	if interaction.Content != nil {
		content = *interaction.Content
	}

	response := &res.InteractionCreateData{
		PostID:        rootPostID,
		AuthorPubkey:  interaction.AuthorPubkey,
		Content:       content,
		MediaList:     convertMediaListToResponse(interaction.MediaList),
		PublishedAt:   interaction.InteractedAt,
		ReplyToPubkey: replyToPubkey, // set the public key of the user replied to
	}

	// Set the corresponding ID field according to the interaction type
	switch interaction.Type {
	case constants.InteractionTypeLike: // kind=3003 returns likeId
		response.LikeId = interaction.EventID
	case constants.InteractionTypeComment: // kind=3002 returns replyId
		response.ReplyId = interaction.EventID
	}

	return response
}

// GetPostInteractionsPaginated gets the comments and likes of a post page by page
func (s *InteractionsService) GetPostInteractionsPaginated(ctx context.Context, postID string, visitorPubkey string, limit int32, cursor string, direction string, interactionType string) (*res.PostInteractionsPaginatedData, error) {
	log.Debugf("interaction page: post=%s, visitor=%s, limit=%d, cursor=%s, direction=%s, type=%s", postID, logmask.Pubkey(visitorPubkey), limit, cursor, direction, interactionType)
	apiCtx := apicontext.New()

	// 1. Verify that the post exists (excluding deleted ones)
	post, err := s.postsRepo.GetPostByID(ctx, postID)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			// A database error is answered like a missing post (unchanged answer): log it here, the answer is logged as a
			// refused request only
			log.Errorf("failed to get post %s for its interaction page: %v", postID, err)
		}
		return nil, xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("get post %s: %w", postID, err))
	}

	// 1.1 View permission of the post: same rule as post detail; in enforce mode a post the visitor may not see is answered like a missing post
	if err := s.postView.GuardPost(apiCtx, post, visitorPubkey, "interactions"); err != nil {
		return nil, err
	}

	// 2. Loop to fetch data until the requirement is met or there is no more data
	result := &res.PostInteractionsPaginatedData{
		PostID: post.EventID,
	}

	// Initialize the corresponding list according to the type parameter
	if interactionType == constants.InteractionTypeLike {
		result.LikeList = make([]res.LikeItem, 0, limit)
	} else if interactionType == constants.InteractionTypeComment {
		result.ReplyList = make([]res.ReplyItem, 0, limit)
	} else {
		result.Items = make([]res.InteractionItem, 0, limit)
	}

	// 1.2 Only the author and mutual friends of the author see the interactions. The answer is the same for every
	// interaction, so it is checked once here instead of once per interaction; a failed check gives an empty page.
	canAccess, err := s.relationsService.InteractionCheck(apiCtx, visitorPubkey, post.AuthorPubkey)
	if err != nil {
		log.Warnf("failed to check access of %s to the interactions of post %s, answering an empty page: %v",
			logmask.Pubkey(visitorPubkey), postID, err)
	}
	if err != nil || !canAccess {
		result.HasMore = false
		result.NextCursor = ""
		return result, nil
	}

	// 1.3 Which likes and comments the visitor may see: the same rule as post detail (enforce filters, shadow only counts
	// and logs, off keeps the old behaviour)
	enforceAudience := s.postView.Enforce()
	var audience *interactionAudience
	if enforceAudience || s.postView.Shadow() {
		audience, err = s.loadInteractionAudience(apiCtx, post, visitorPubkey)
		if err != nil {
			if enforceAudience {
				return nil, xerror.Wrap(xerror.ErrInternalServerError,
					fmt.Errorf("post-view: get the friend list of %s for the interactions of post %s: %w", logmask.Pubkey(visitorPubkey), postID, err))
			}
			log.Warnf("[post-view] shadow: failed to get the friend list for the interactions of post %s: %v", postID, err)
		}
	}
	shadowHidden := 0
	// Failed parent access checks: logged once per call after the loop, not once per interaction
	parentCheckFailures := 0
	var firstParentCheckErr error

	if limit <= 0 {
		return result, nil
	}

	const repoLimit = 50 // number requested from the repo each time
	currentCursor := cursor
	var allParentEventIDs []string
	var allParentEventMap = make(map[string]string)

	pageLen := func() int {
		switch interactionType {
		case constants.InteractionTypeLike:
			return len(result.LikeList)
		case constants.InteractionTypeComment:
			return len(result.ReplyList)
		default:
			return len(result.Items)
		}
	}

	// returnable reports whether interaction goes into the page: it has the requested type and the visitor may see it
	returnable := func(interaction *modelGorm.PostInteraction) bool {
		switch interaction.Type {
		case constants.InteractionTypeLike, constants.InteractionTypeComment:
			if interactionType != "" && interaction.Type != interactionType {
				return false
			}
		default:
			return false
		}

		if enforceAudience {
			// Same rule as post detail (it also covers the author of the comment a reply answers)
			return audience.visible(interaction, allParentEventMap)
		}

		// For the comment type, if there is a parent_event_id, the visibility permission of the parent content must be checked
		if interaction.Type == constants.InteractionTypeComment && interaction.ParentEventID != nil {
			if parentAuthorPubkey, exists := allParentEventMap[*interaction.ParentEventID]; exists {
				parentCanAccess, err := s.relationsService.InteractionCheck(apiCtx, visitorPubkey, parentAuthorPubkey)
				if err != nil {
					parentCheckFailures++
					if firstParentCheckErr == nil {
						firstParentCheckErr = fmt.Errorf("interaction %s: %w", interaction.EventID, err)
					}
					return false
				}

				return parentCanAccess
			}
		}

		return true
	}

	// The page is filled with up to limit returnable interactions, nearest the cursor first; after that the loop only looks
	// for one more. hasMore is true exactly when one exists, so no interaction is skipped and the last page is never empty.
	// "forward" walks towards older interactions; the page is returned in ascending time order either way.
	backward := direction == constants.DirectionForward
	pageFull := false
	for {
		// Fetch a batch of data
		paginatedInteractions, err := s.postsRepo.GetPostInteractionsPaginated(ctx, postID, repoLimit, currentCursor, direction, interactionType)
		if err != nil {
			return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get interaction page of post %s: %w", postID, err))
		}

		// If there is no more data, break out of the loop
		if len(paginatedInteractions.Items) == 0 {
			result.HasMore = false
			break
		}

		// Collect the parent event IDs
		for _, interaction := range paginatedInteractions.Items {
			if interaction.Type == constants.InteractionTypeComment && interaction.ParentEventID != nil {
				allParentEventIDs = append(allParentEventIDs, *interaction.ParentEventID)
			}
		}

		// Query the parent interactions in batch (only the new parent IDs)
		if len(allParentEventIDs) > 0 {
			parentInteractions, err := s.postsRepo.GetInteractionsByEventIDs(ctx, allParentEventIDs)
			if err != nil {
				log.Warnf("failed to get the parent interactions of %d comments of post %s: %v",
					len(allParentEventIDs), postID, err)
			} else {
				for _, parent := range parentInteractions {
					allParentEventMap[parent.EventID] = parent.AuthorPubkey
				}
			}
			// Clear the processed parent IDs
			allParentEventIDs = allParentEventIDs[:0]
		}

		// Process the data of the current batch from the cursor outwards: ascending for next, descending for forward
		batch := paginatedInteractions.Items
		for k := range batch {
			interaction := batch[k]
			if backward {
				interaction = batch[len(batch)-1-k]
			}

			if !returnable(&interaction) {
				continue
			}

			if pageFull {
				// One more interaction the visitor may see exists after the last one of the page
				result.HasMore = true
				break
			}

			if !enforceAudience && audience != nil && !audience.visible(&interaction, allParentEventMap) {
				shadowHidden++
			}

			// Build the returned item according to the type
			switch interaction.Type {
			case constants.InteractionTypeLike:
				if interactionType == constants.InteractionTypeLike || interactionType == "" {
					if interactionType == constants.InteractionTypeLike {
						// Return the LikeList format
						likeItem := res.LikeItem{
							LikeID:       interaction.EventID,
							AuthorPubkey: interaction.AuthorPubkey,
							PublishedAt:  interaction.InteractedAt,
						}
						result.LikeList = append(result.LikeList, likeItem)
					} else {
						// Return the generic Items format
						item := res.InteractionItem{
							EventID:      interaction.EventID,
							Type:         s.convertInteractionTypeToInt(interaction.Type),
							AuthorPubkey: interaction.AuthorPubkey,
							InteractedAt: interaction.InteractedAt,
						}
						result.Items = append(result.Items, item)
					}
				}
			case constants.InteractionTypeComment:
				if interactionType == constants.InteractionTypeComment || interactionType == "" {
					if interactionType == constants.InteractionTypeComment {
						// Return the ReplyList format
						replyToPubkey := ""
						if interaction.ParentEventID != nil {
							replyToPubkey = allParentEventMap[*interaction.ParentEventID]
						}

						replyItem := res.ReplyItem{
							ReplyID:       interaction.EventID,
							AuthorPubkey:  interaction.AuthorPubkey,
							ReplyToPubkey: replyToPubkey,
							Content:       s.getInteractionContent(interaction.Content),
							MediaList:     convertMediaListToResponse(interaction.MediaList),
							PublishedAt:   interaction.InteractedAt,
						}
						result.ReplyList = append(result.ReplyList, replyItem)
					} else {
						// Return the generic Items format
						item := res.InteractionItem{
							EventID:      interaction.EventID,
							Type:         s.convertInteractionTypeToInt(interaction.Type),
							AuthorPubkey: interaction.AuthorPubkey,
							InteractedAt: interaction.InteractedAt,
						}
						if interaction.Content != nil {
							item.Content = *interaction.Content
						}
						item.MediaList = convertMediaListToResponse(interaction.MediaList)
						if interaction.ParentEventID != nil {
							item.ReplyToPubkey = allParentEventMap[*interaction.ParentEventID]
						}
						result.Items = append(result.Items, item)
					}
				}
			}

			pageFull = pageLen() >= int(limit)
		}

		// Stop when one more interaction was found or the database has no more data; otherwise continue after this batch
		if result.HasMore || !paginatedInteractions.HasMore || paginatedInteractions.NextCursor == "" {
			break
		}

		currentCursor = paginatedInteractions.NextCursor
	}

	if parentCheckFailures > 0 {
		log.Warnf("failed to check access of %s to the parents of %d replies of post %s, the replies are hidden; first error: %v",
			logmask.Pubkey(visitorPubkey), parentCheckFailures, postID, firstParentCheckErr)
	}

	if shadowHidden > 0 {
		log.Infof("[post-view] shadow: interactions of post %s would hide %d items for visitor %s (not friends of the visitor)",
			postID, shadowHidden, logmask.Pubkey(visitorPubkey))
	}

	// Set the next-page cursor
	if result.HasMore {
		if interactionType == constants.InteractionTypeLike && len(result.LikeList) > 0 {
			// For LikeList, we need to find the EventID of the last LikeItem
			result.NextCursor = result.LikeList[len(result.LikeList)-1].LikeID
		} else if interactionType == constants.InteractionTypeComment && len(result.ReplyList) > 0 {
			// For ReplyList, we need to find the EventID of the last ReplyItem
			result.NextCursor = result.ReplyList[len(result.ReplyList)-1].ReplyID
		} else if len(result.Items) > 0 {
			// For the generic Items
			result.NextCursor = result.Items[len(result.Items)-1].EventID
		}
	} else {
		result.NextCursor = ""
		result.HasMore = false
	}

	// The page was collected from the cursor outwards (so the cursor above is the item farthest from it); forward pages
	// are returned in ascending time order like the others
	if backward {
		slices.Reverse(result.LikeList)
		slices.Reverse(result.ReplyList)
		slices.Reverse(result.Items)
	}

	log.Debugf("interaction page: type=%s, likeList=%d, replyList=%d, items=%d, hasMore=%t, nextCursor=%s",
		interactionType, len(result.LikeList), len(result.ReplyList), len(result.Items), result.HasMore, result.NextCursor)
	return result, nil
}

// interactionAudience is the interaction filter of post detail (PostsService.GetPostDetail), used by the interaction
// list: the post author sees every like and comment; anyone else sees a like or comment only when its author is the
// visitor or a mutual friend of the visitor, and a reply only when the comment it answers is still there and its author is
// also the visitor or a mutual friend.
type interactionAudience struct {
	isPostAuthor bool
	friends      map[string]bool // the visitor and the visitor's mutual friends
}

// visible reports whether the visitor may see interaction; parentAuthors maps the event id of a comment to its author.
func (a *interactionAudience) visible(interaction *modelGorm.PostInteraction, parentAuthors map[string]string) bool {
	if a.isPostAuthor {
		return true
	}

	if !a.friends[interaction.AuthorPubkey] {
		return false
	}

	if interaction.Type == constants.InteractionTypeComment && interaction.ParentEventID != nil {
		parentAuthor, ok := parentAuthors[*interaction.ParentEventID]
		if !ok || !a.friends[parentAuthor] {
			return false
		}
	}

	return true
}

// loadInteractionAudience builds the filter for visitorPubkey; the friend list is only read when the visitor is not the
// post author.
func (s *InteractionsService) loadInteractionAudience(ctx *apicontext.ApiContext, post *modelGorm.Post, visitorPubkey string) (*interactionAudience, error) {
	audience := &interactionAudience{
		isPostAuthor: visitorPubkey == post.AuthorPubkey,
		friends:      map[string]bool{visitorPubkey: true},
	}
	if audience.isPostAuthor {
		return audience, nil
	}

	friends, _, err := s.relationsService.GetFriendsList(ctx, visitorPubkey, 0, 0)
	if err != nil {
		return nil, err
	}

	for _, friend := range friends {
		audience.friends[friend.Pubkey] = true
	}

	return audience, nil
}

// convertInteractionTypeToInt converts the string interaction type to a numeric type
func (s *InteractionsService) convertInteractionTypeToInt(interactionType string) int {
	switch interactionType {
	case constants.InteractionTypeLike:
		return 1 // like
	case constants.InteractionTypeComment:
		return 2 // comment
	default:
		return 0 // unknown type
	}
}

// getInteractionContent gets the interaction content
func (s *InteractionsService) getInteractionContent(content *string) string {
	if content == nil {
		return ""
	}
	return *content
}
