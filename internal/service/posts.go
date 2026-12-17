package service

import (
	"context"
	"errors"
	"fmt"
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

type PostsService struct {
	postsRepo        *repo.PostsRepo
	relationsService *RelationsService
	notifyService    *NotifyService
	relationsRepo    *repo.RelationsRepo
	privacyRepo      *repo.PrivacyRepo
	mediaRevoker     *MediaRevoker
	postView         *PostViewService
}

func NewPostsService(
	postsRepo *repo.PostsRepo,
	relationsService *RelationsService,
	notifyService *NotifyService,
	relationsRepo *repo.RelationsRepo,
	privacyRepo *repo.PrivacyRepo,
	mediaRevoker *MediaRevoker,
	postView *PostViewService,
) *PostsService {
	return &PostsService{
		postsRepo:        postsRepo,
		relationsService: relationsService,
		notifyService:    notifyService,
		relationsRepo:    relationsRepo,
		privacyRepo:      privacyRepo,
		mediaRevoker:     mediaRevoker,
		postView:         postView,
	}
}

// convertDurationToMilliseconds converts seconds to milliseconds
func convertDurationToMilliseconds(duration *int64) *int64 {
	if duration == nil {
		return nil
	}
	ms := *duration * constants.SecondsToMilliseconds
	return &ms
}

// convertMediaListToResponse converts the media list to the response format
func convertMediaListToResponse(mediaList modelGorm.MediaList) []res.MediaItem {
	if len(mediaList) == 0 {
		return []res.MediaItem{}
	}

	result := make([]res.MediaItem, len(mediaList))
	for i, media := range mediaList {
		mediaContent := res.MediaContent{URL: media.URL}

		switch media.Type {
		case constants.MediaTypeImage:
			mediaContent.Width = media.Width
			mediaContent.Height = media.Height
		case constants.MediaTypeVideo:
			mediaContent.Width = media.Width
			mediaContent.Height = media.Height
			mediaContent.Duration = convertDurationToMilliseconds(media.Duration)
			if media.Cover != "" {
				mediaContent.Cover = media.Cover
			}
		case constants.MediaTypeAudio:
			mediaContent.Duration = convertDurationToMilliseconds(media.Duration)
		}

		if media.Thumbnail != "" {
			mediaContent.Thumbnail = media.Thumbnail
		}

		result[i] = res.MediaItem{
			Type:    media.Type,
			Content: mediaContent,
		}
	}
	return result
}

// CreatePost creates a post
func (s *PostsService) CreatePost(ctx context.Context, request *req.PostEventSubmit) (*res.PostCreateData, error) {
	eventID := request.Event.ID

	// 1. Idempotency check: check whether the publish event has already been processed
	publishEventExists, err := s.postsRepo.CheckEventExistsByKind(ctx, eventID, constants.EventKindPost)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check event %s exists: %w", eventID, err))
	}

	if publishEventExists {
		log.Debugf("post event %s already submitted, answering with the stored post", eventID)
		return s.handleExistingPost(ctx, eventID)
	}

	// 2. Handle the publish-after-deletion scenario
	deletedPost, err := s.postsRepo.GetPostByIDIncludeDeleted(ctx, eventID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("check deleted post %s: %w", eventID, err))
	}

	var post *modelGorm.Post
	if deletedPost != nil && deletedPost.DeletedAt != nil {
		// Scenario: delete first, publish later; return success but do not create (the deleted state is kept)
		log.Debugf("post %s was deleted before, answering success without creating it", eventID)
		return &res.PostCreateData{}, nil
	} else if deletedPost == nil {
		// Scenario: publish a new post normally
		post, err = s.postsRepo.CreatePost(ctx, request)
	} else {
		// Scenario: a state that should not happen
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("inconsistent data: post %s exists, is not deleted and has no publish event", eventID))
	}

	if err != nil {
		return nil, xerror.Wrap(xerror.ErrPostsCreateFailed, fmt.Errorf("create post %s: %w", eventID, err))
	}

	log.Infof("post created: id=%s, author=%s", eventID, logmask.Pubkey(request.Event.Pubkey))

	// Publishing an own v1 file that was revoked earlier lifts the revocation (no-op while the switch is off)
	s.mediaRevoker.OnMediaPublished(ctx, post.AuthorPubkey, post.MediaList)

	apiCtx := apicontext.New()
	s.notifyService.ProcessNotification(apiCtx, nil, post, constant.NotificationInsert)

	return s.buildPostCreateResponse(post), nil
}

// handleExistingPost handles an already existing post
func (s *PostsService) handleExistingPost(ctx context.Context, eventID string) (*res.PostCreateData, error) {
	post, err := s.postsRepo.GetPostByIDIncludeDeleted(ctx, eventID)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get existing post %s: %w", eventID, err))
	}
	if post == nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("inconsistent data: event %s exists but its post does not", eventID))
	}

	// If the post is deleted, return an empty response
	if post.DeletedAt != nil {
		log.Debugf("post %s is deleted, answering an empty response", eventID)
		return &res.PostCreateData{}, nil
	}

	return s.buildPostCreateResponse(post), nil
} // buildPostCreateResponse builds the post creation response
func (s *PostsService) buildPostCreateResponse(post *modelGorm.Post) *res.PostCreateData {
	// Convert ArticleInfo from the gorm model to the response model
	var articleInfoPtr *res.ArticleInfo

	if post.ArticleInfo != nil {
		articleInfoPtr = &res.ArticleInfo{
			Title:     post.ArticleInfo.Title,
			Picture:   post.ArticleInfo.Picture,
			Name:      post.ArticleInfo.Name,
			ArticleId: post.ArticleInfo.ArticleId,
			AccountId: post.ArticleInfo.AccountId,
		}
	}
	// If post.ArticleInfo is nil, articleInfoPtr stays nil

	return &res.PostCreateData{
		PostID:       post.EventID,
		AuthorPubkey: post.AuthorPubkey,
		Content:      post.Content,
		ArticleInfo:  articleInfoPtr,
		MediaList:    convertMediaListToResponse(post.MediaList),
		PublishedAt:  post.PublishedAt,
		DeletedAt:    post.DeletedAt,
	}
}

// GetPostDetail returns the post detail
func (s *PostsService) GetPostDetail(ctx context.Context, eventID string, visitorPubkey string) (*res.PostDetailData, error) {
	// Convert context to ApiContext
	apiCtx := &apicontext.ApiContext{Context: ctx}

	// 0. Permission check: get the pubkey list of the friends and the user themself
	friendItemList, _, err := s.relationsRepo.GetFriendsList(apiCtx, visitorPubkey, 0, 0)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get friend list of %s: %w", logmask.Pubkey(visitorPubkey), err))
	}
	var friendList []string
	friendMap := make(map[string]bool)
	friendList = append(friendList, visitorPubkey)
	friendMap[visitorPubkey] = true
	for _, item := range friendItemList {
		friendList = append(friendList, item.TargetPubkey)
		friendMap[item.TargetPubkey] = true
	}

	friendsPrivacy, err := s.privacyRepo.FetchBatchPrivacySettings(apiCtx, friendList)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get privacy settings of %d friends of %s: %w",
			len(friendList), logmask.Pubkey(visitorPubkey), err))
	}
	friendCfgMap := make(map[string]int)
	for _, friendPrivacy := range friendsPrivacy {
		if friendPrivacy.Pubkey == visitorPubkey {
			friendCfgMap[friendPrivacy.Pubkey] = 0
		} else {
			friendCfgMap[friendPrivacy.Pubkey] = friendPrivacy.DefaultFriendsViewScope
		}
	}

	// 1. Get the post information (excluding deleted ones)
	post, err := s.postsRepo.GetPostByID(ctx, eventID)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			// A database error is answered like a missing post (unchanged answer): log it here, the answer is logged as a
			// refused request only
			log.Errorf("failed to get post %s for its detail: %v", eventID, err)
		}
		return nil, xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("get post %s: %w", eventID, err))
	}

	// 2. Permission check: same rule as the profile page; in enforce mode a post the visitor may not see is answered like a missing post
	if err := s.postView.GuardPost(apiCtx, post, visitorPubkey, "detail"); err != nil {
		return nil, err
	}
	isPostAuthor := visitorPubkey == post.AuthorPubkey

	// 3. Get the interaction information in batch
	interactionMap, err := s.postsRepo.GetBatchPostInteractions(apiCtx, []modelGorm.Post{*post})
	if err != nil {
		log.Warnf("failed to get the interactions of post %s, answering the detail without them: %v", post.EventID, err)
		interactionMap = map[string][]*modelGorm.PostInteraction{}
	}

	// Count the likes and comments
	interactions := interactionMap[post.EventID]
	likesCount := int64(0)
	repliesCount := int64(0)
	likeList := make([]res.LikeItem, 0)
	replyList := make([]res.ReplyItem, 0)
	interactionAuthorMap := make(map[string]string)
	for _, it := range interactions {
		interactionAuthorMap[it.EventID] = it.AuthorPubkey
	}

	for _, interaction := range interactions {
		switch interaction.Type {
		case "like":
			_, ok := friendMap[interaction.AuthorPubkey]
			if !ok && !isPostAuthor {
				continue
			}
			likeItem := res.LikeItem{
				LikeID:       interaction.EventID,
				AuthorPubkey: interaction.AuthorPubkey,
				PublishedAt:  interaction.InteractedAt,
			}
			likeList = append(likeList, likeItem)
			likesCount++
		case "comment":
			_, ok := friendMap[interaction.AuthorPubkey]
			if !ok && !isPostAuthor {
				continue
			}
			if interaction.ParentEventID != nil {
				replyToPubkey, ok := interactionAuthorMap[*interaction.ParentEventID]
				if !ok && !isPostAuthor {
					continue
				}
				_, ok = friendMap[replyToPubkey]
				if !ok && !isPostAuthor {
					continue
				}
			}

			reply := res.ReplyItem{
				ReplyID:       interaction.EventID,
				AuthorPubkey:  interaction.AuthorPubkey,
				ReplyToPubkey: "",
				Content:       "",
				MediaList:     []res.MediaItem{},
				PublishedAt:   interaction.InteractedAt,
			}

			if interaction.Content != nil {
				reply.Content = *interaction.Content
			}
			if interaction.ParentEventID == nil {
				reply.ReplyToPubkey = ""
			} else {
				authorPubkey, ok := interactionAuthorMap[*interaction.ParentEventID]
				if !ok {
					reply.ReplyToPubkey = ""
				}
				reply.ReplyToPubkey = authorPubkey
			}

			// Convert the comment media
			var replyMediaList []res.MediaItem = make([]res.MediaItem, 0)
			for _, media := range interaction.MediaList {
				item := res.MediaItem{Type: media.Type}
				switch media.Type {
				case constant.MediaTypeImage:
					imageData := res.MediaContent{
						URL:       media.URL,
						Thumbnail: media.Thumbnail,
					}
					if media.Width != nil {
						imageData.Width = media.Width
					}
					if media.Height != nil {
						imageData.Height = media.Height
					}
					item.Content = imageData

				case constant.MediaTypeVideo:
					videoData := res.MediaContent{
						URL:       media.URL,
						Duration:  convertDurationToMilliseconds(media.Duration),
						Cover:     getCoverURLForSquare(media),
						Thumbnail: media.Thumbnail,
					}
					if media.Width != nil {
						videoData.Width = media.Width
					}
					if media.Height != nil {
						videoData.Height = media.Height
					}
					item.Content = videoData

				case constant.MediaTypeAudio:
					item.Content = res.MediaContent{
						URL:       media.URL,
						Duration:  convertDurationToMilliseconds(media.Duration),
						Thumbnail: media.Thumbnail,
					}

				default:
					continue
				}
				replyMediaList = append(replyMediaList, item)
			}
			reply.MediaList = replyMediaList
			replyList = append(replyList, reply)
			repliesCount++
		}
	}
	if len(likeList) > 100 {
		likeList = likeList[:100]
	}
	if len(replyList) > 100 {
		replyList = replyList[:100]
	}

	// 6. Build the response (the interaction list is filtered by the visitor's permission, but the counts come from the complete analysis)
	remindPubkeys := post.RemindPubkeys
	if remindPubkeys == nil {
		remindPubkeys = []string{}
	}

	var articleInfoPtr *res.ArticleInfo

	// Convert ArticleInfo from the gorm model to the response model
	if post.ArticleInfo != nil {
		articleInfoPtr = &res.ArticleInfo{
			Title:     post.ArticleInfo.Title,
			Picture:   post.ArticleInfo.Picture,
			Name:      post.ArticleInfo.Name,
			ArticleId: post.ArticleInfo.ArticleId,
			AccountId: post.ArticleInfo.AccountId,
		}
	}
	// If post.ArticleInfo is nil, articleInfoPtr stays nil

	return &res.PostDetailData{
		PostID:        post.EventID,
		AuthorPubkey:  post.AuthorPubkey,
		Content:       post.Content,
		ArticleInfo:   articleInfoPtr,
		RemindPubkeys: remindPubkeys,
		MediaList:     convertMediaListToResponse(post.MediaList),
		LikeList:      likeList,
		LikesCount:    likesCount, // accurate count based on the complete data
		ReplyList:     replyList,
		RepliesCount:  repliesCount, // accurate count based on the complete data
		PublishedAt:   post.PublishedAt,
	}, nil
}

// DeletePostByID deletes a post by PostID and Pubkey (the new simplified delete logic)
func (s *PostsService) DeletePostByID(ctx context.Context, postID string, pubkey string) error {
	log.Debugf("deleting post %s by pubkey %s", postID, logmask.Pubkey(pubkey))

	// 1. First check whether the post exists (including deleted ones)
	post, err := s.postsRepo.GetPostByIDIncludeDeleted(ctx, postID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("post %s: %w", postID, err))
		}
		return xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get post %s: %w", postID, err))
	}

	// 2. Verify the delete permission (only the post author can delete)
	if post.AuthorPubkey != pubkey {
		log.Infof("post delete refused: %s is not the author of post %s (author %s)",
			logmask.Pubkey(pubkey), postID, logmask.Pubkey(post.AuthorPubkey))
		return xerror.ErrPostsDeletePermissionDenied
	}

	// 3. If the post is already deleted, return success directly (duplicate delete request)
	if post.DeletedAt != nil {
		log.Debugf("post %s already deleted, delete treated as done", postID)
		return nil
	}

	// 4. Perform the delete: update the deleted_at field of the posts and events tables
	now := time.Now().UnixMilli()
	if err := s.postsRepo.MarkPostAsDeleted(ctx, postID, pubkey, now); err != nil {
		return xerror.Wrap(xerror.ErrPostsDeleteFailed, fmt.Errorf("mark post %s deleted: %w", postID, err))
	}

	// Revoke the author's own v1 links that are no longer referenced (in the background, failures are only logged;
	// no-op while the switch is off)
	s.mediaRevoker.OnPostDeleted(ctx, post)

	deletedPost, err := s.postsRepo.GetPostByIDIncludeDeleted(ctx, postID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return xerror.Wrap(xerror.ErrPostsEventNotFound, fmt.Errorf("deleted post %s: %w", postID, err))
		}
		return xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get deleted post %s: %w", postID, err))
	}
	apiCtx := apicontext.New()
	s.notifyService.ProcessNotification(apiCtx, nil, deletedPost, constant.NotificationDelete)

	log.Infof("post deleted: id=%s, author=%s", postID, logmask.Pubkey(pubkey))
	return nil
}
