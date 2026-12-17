package service

import (
	"fmt"

	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
)

// getCoverURLForSquare gets the cover URL from a media item (video type only)
func getCoverURLForSquare(media modelGorm.MediaItem) string {
	if media.Type == 2 && media.Cover != "" { // 2 = video
		return media.Cover
	}
	return ""
}

// convertDuration converts the duration to int64
func convertDuration(duration *int64) int64 {
	if duration == nil {
		return 0
	}
	ms := *duration
	return ms
}

type SquareService struct {
	PostsRepo      *repo.PostsRepo
	EntryPointRepo *repo.EntryPointRepo
	RelationsRepo  *repo.RelationsRepo
	PrivacyRepo    *repo.PrivacyRepo
	PrivacyService *PrivacyService
	PostView       *PostViewService
}

func NewSquareService(
	postsRepo *repo.PostsRepo,
	entryPointRepo *repo.EntryPointRepo,
	relationsRepo *repo.RelationsRepo,
	privacyRepo *repo.PrivacyRepo,
	privacyService *PrivacyService,
	postView *PostViewService,
) *SquareService {
	return &SquareService{
		PostsRepo:      postsRepo,
		EntryPointRepo: entryPointRepo,
		RelationsRepo:  relationsRepo,
		PrivacyRepo:    privacyRepo,
		PrivacyService: privacyService,
		PostView:       postView,
	}
}

// GetSquareFeed gets the Moments square feed
func (s *SquareService) GetSquareFeed(ctx *apicontext.ApiContext, pubkey string, limit int32, cursor, direction string) (*res.SquareFeedPage, error) {
	ctx.Trace()

	// 0. Permission check: get the pubkey list of the friends and the user themself
	friendItemList, _, err := s.RelationsRepo.GetFriendsList(ctx, pubkey, 0, 0)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("square feed: get friend list of %s: %w", logmask.Pubkey(pubkey), err))
	}
	var friendList []string
	friendMap := make(map[string]bool)
	friendList = append(friendList, pubkey)
	friendMap[pubkey] = true
	for _, item := range friendItemList {
		friendList = append(friendList, item.TargetPubkey)
		friendMap[item.TargetPubkey] = true
	}

	friendsPrivacy, err := s.PrivacyRepo.FetchBatchPrivacySettings(ctx, friendList)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("square feed: get privacy settings of %d friends of %s: %w",
			len(friendList), logmask.Pubkey(pubkey), err))
	}
	friendCfgMap := make(map[string]int)
	for _, friendPrivacy := range friendsPrivacy {
		if friendPrivacy.Pubkey == pubkey {
			friendCfgMap[friendPrivacy.Pubkey] = 0
		} else {
			friendCfgMap[friendPrivacy.Pubkey] = friendPrivacy.DefaultFriendsViewScope
		}
	}

	// 1. Get the post list of this user's friends (in enforce mode filtered by each author's friends view scope)
	posts, err := s.PostsRepo.GetFriendsPosts(ctx, pubkey, int(limit), cursor, direction, friendList, friendCfgMap, s.PostView.Enforce())
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("square feed: get friends' posts for %s: %w", logmask.Pubkey(pubkey), err))
	}
	s.PostView.ShadowFeed(pubkey, posts, friendCfgMap)

	// 2. Record the entry point
	if cursor == "" && len(posts) > 0 {
		// Record the ID of the latest post as the entry point
		lastPostID := posts[0].EventID
		err = s.recordEnterPoint(ctx, pubkey, lastPostID)
		if err != nil {
			// A failure to record the entry point does not affect the main function; continue and return the response
			log.Warnf("failed to record the enter point of %s (last post %s), feed answered anyway: %v", logmask.Pubkey(pubkey), lastPostID, err)
		}
	}

	// 3. Get the interaction information in batch
	interactionMap, err := s.PostsRepo.GetBatchPostInteractions(ctx, posts)
	if err != nil {
		log.Warnf("square feed: failed to get the interactions of %d posts for %s, answering the posts without them: %v",
			len(posts), logmask.Pubkey(pubkey), err)
		interactionMap = map[string][]*modelGorm.PostInteraction{}
	}

	// 4. Convert to the response format
	postList := make([]res.SquarePost, 0)
	for _, post := range posts {
		// Convert the media list
		mediaList := make([]res.SquareMediaItem, 0)
		for _, media := range post.MediaList {
			item := res.SquareMediaItem{Type: media.Type}
			switch media.Type {
			case constant.MediaTypeImage:
				imageData := res.ImageData{
					URL:       media.URL,
					Thumbnail: media.Thumbnail,
				}
				if media.Width != nil {
					imageData.Width = *media.Width
				}
				if media.Height != nil {
					imageData.Height = *media.Height
				}
				item.Content = &imageData

			case constant.MediaTypeVideo:
				videoData := res.VideoData{
					URL:       media.URL,
					Duration:  convertDuration(media.Duration),
					Cover:     getCoverURLForSquare(media),
					Thumbnail: media.Thumbnail,
				}
				if media.Width != nil {
					videoData.Width = *media.Width
				}
				if media.Height != nil {
					videoData.Height = *media.Height
				}
				item.Content = &videoData

			case constant.MediaTypeAudio:
				item.Content = &res.AudioData{
					URL:      media.URL,
					Duration: convertDuration(media.Duration),
				}

			default:
				continue
			}
			mediaList = append(mediaList, item)
		}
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

		// Count the likes and comments
		interactions := interactionMap[post.EventID]
		likesCount := int64(0)
		repliesCount := int64(0)
		likeList := make([]res.LikeItem, 0)
		replyList := make([]res.SquareReplyItem, 0)
		interactionAuthorMap := make(map[string]string)
		for _, it := range interactions {
			interactionAuthorMap[it.EventID] = it.AuthorPubkey
		}
		isSelf := post.AuthorPubkey == pubkey

		for _, interaction := range interactions {
			switch interaction.Type {
			case "like":
				_, ok := friendMap[interaction.AuthorPubkey]
				if !ok && !isSelf {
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
				if !ok && !isSelf {
					continue
				}
				if interaction.ParentEventID != nil && interaction.ParentPubkey != nil {
					replyToPubkey, ok := interactionAuthorMap[*interaction.ParentEventID]
					if !ok {
						continue
					}
					_, ok = friendMap[replyToPubkey]
					if !ok && !isSelf {
						continue
					}
				}

				reply := res.SquareReplyItem{
					ReplyID:       interaction.EventID,
					AuthorPubkey:  interaction.AuthorPubkey,
					ReplyToPubkey: "",
					Content:       "",
					MediaList:     []res.SquareMediaItem{},
					PublishedAt:   interaction.InteractedAt,
				}

				if interaction.Content != nil {
					reply.Content = *interaction.Content
				}
				reply.ReplyToPubkey = ""
				if interaction.ParentEventID != nil {
					if authorPubkey, ok := interactionAuthorMap[*interaction.ParentEventID]; ok {
						reply.ReplyToPubkey = authorPubkey
					}
				}

				commentMediaList := interaction.MediaList

				// Convert the comment media
				var replyMediaList []res.SquareMediaItem
				for _, media := range commentMediaList {
					item := res.SquareMediaItem{Type: media.Type}
					switch media.Type {
					case constant.MediaTypeImage:
						imageData := res.ImageData{
							URL:       media.URL,
							Thumbnail: media.Thumbnail,
						}
						if media.Width != nil {
							imageData.Width = *media.Width
						}
						if media.Height != nil {
							imageData.Height = *media.Height
						}
						item.Content = &imageData

					case constant.MediaTypeVideo:
						videoData := res.VideoData{
							URL:       media.URL,
							Duration:  convertDuration(media.Duration),
							Cover:     getCoverURLForSquare(media),
							Thumbnail: media.Thumbnail,
						}
						if media.Width != nil {
							videoData.Width = *media.Width
						}
						if media.Height != nil {
							videoData.Height = *media.Height
						}
						item.Content = &videoData

					case constant.MediaTypeAudio:
						item.Content = &res.AudioData{
							URL:      media.URL,
							Duration: convertDuration(media.Duration),
						}

					default:
						continue
					}
					reply.MediaList = append(replyMediaList, item)
				}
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

		squarePost := res.SquarePost{
			PostID:       post.EventID,
			AuthorPubkey: post.AuthorPubkey,
			Content:      post.Content,
			ArticleInfo:  articleInfoPtr,
			MediaList:    mediaList,
			LikeList:     likeList,
			LikesCount:   likesCount,
			ReplyList:    replyList,
			RepliesCount: repliesCount,
			PublishedAt:  post.PublishedAt,
		}

		postList = append(postList, squarePost)
	}

	// 5. Get the user's Moments settings
	momentsUserSetting, err := s.PrivacyService.GetPrivacySettings(ctx, pubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("square feed: %w", err))
	}
	momentsUserSettingObj := &res.PrivacySetting{
		Pubkey:                  momentsUserSetting.Pubkey,
		MomentsBackgroundUrl:    momentsUserSetting.MomentsBackgroundUrl,
		DefaultFriendsViewScope: momentsUserSetting.DefaultFriendsViewScope,
		StrangersCanViewLastTen: momentsUserSetting.StrangersCanViewLastTen,
	}

	// 6. Build the response
	responseData := &res.SquareFeedPage{
		MomentsUserSetting: momentsUserSettingObj,
		PostList:           postList,
	}

	return responseData, nil
}

// recordEnterPoint records the time point at which a user enters the square
func (s *SquareService) recordEnterPoint(ctx *apicontext.ApiContext, userPubkey string, lastPostID string) error {
	// Call EntryPointRepo to record the entry point
	// Records:
	// 1. The last post ID (lastPostId) - the newest one in this result
	// 2. The entry timestamp (enterAtMs) - a millisecond timestamp

	return s.EntryPointRepo.RecordEnterPoint(ctx, userPubkey, lastPostID)
}

// GetUserSquarePosts gets the Moments profile page posts of a given user
func (s *SquareService) GetUserSquarePosts(ctx *apicontext.ApiContext, pubkey, targetPubkey string, limit int32, cursor, direction string) (*res.SquareFeedPage, error) {
	ctx.Trace()

	// 1. Get the privacy settings of the visited user and check the access permission
	privacy, err := s.PrivacyService.GetPrivacySettings(ctx, targetPubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("user posts: %w", err))
	}
	// Build the user's Moments settings
	momentsUserSettingObj := &res.PrivacySetting{
		Pubkey:                  privacy.Pubkey,
		MomentsBackgroundUrl:    privacy.MomentsBackgroundUrl,
		DefaultFriendsViewScope: privacy.DefaultFriendsViewScope,
		StrangersCanViewLastTen: privacy.StrangersCanViewLastTen,
	}

	// 2. Check the access permission logic and query the target user's posts
	isSelf := targetPubkey == pubkey
	isMutualFriend := false
	var posts []modelGorm.Post
	if !isSelf {
		// Check whether the other party has blocked you
		relation, err := s.RelationsRepo.FindRelation(ctx, targetPubkey, pubkey)
		if err != nil {
			// Unchanged behaviour: a failed lookup is answered like a block (empty page)
			log.Warnf("user posts: failed to get the relation of %s to %s, answering an empty page: %v",
				logmask.Pubkey(targetPubkey), logmask.Pubkey(pubkey), err)
		}
		if err != nil || (relation != nil && relation.IsBlock) {
			return &res.SquareFeedPage{
				MomentsUserSetting: momentsUserSettingObj,
				PostList:           []res.SquarePost{},
			}, nil
		}

		fromTarget := s.hasFriendAccess(ctx, targetPubkey, pubkey)
		fromVisitor := s.hasFriendAccess(ctx, pubkey, targetPubkey)
		isMutualFriend = fromTarget && fromVisitor

		if isMutualFriend {
			// Two-way friends: return all content, controlled by the DefaultFriendsViewScope permission
			// The later filter logic can use privacy.DefaultFriendsViewScope to decide the range
			posts, err = s.PostsRepo.GetUserPosts(ctx, targetPubkey, int(limit), cursor, direction, privacy.DefaultFriendsViewScope, false)
			if err != nil {
				return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("user posts: get posts of mutual friend %s: %w", logmask.Pubkey(targetPubkey), err))
			}
		} else {
			// Not a friend
			if !privacy.StrangersCanViewLastTen {
				// Strangers cannot view
				return &res.SquareFeedPage{
					MomentsUserSetting: momentsUserSettingObj,
					PostList:           []res.SquarePost{},
				}, nil
			}
			// If strangers are allowed to view, GetUserPosts can limit internally to the last 10
			posts, err = s.PostsRepo.GetStrangerPosts(ctx, targetPubkey, 10, privacy.DefaultFriendsViewScope, false)
			if err != nil {
				return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("user posts: get recent posts of %s for a stranger: %w", logmask.Pubkey(targetPubkey), err))
			}
		}
	} else {
		posts, err = s.PostsRepo.GetUserPosts(ctx, targetPubkey, int(limit), cursor, direction, 0, false)
		if err != nil {
			return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("user posts: get own posts of %s: %w", logmask.Pubkey(targetPubkey), err))
		}
	}

	friendItemList, _, err := s.RelationsRepo.GetFriendsList(ctx, pubkey, 0, 0)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("user posts: get friend list of %s: %w", logmask.Pubkey(pubkey), err))
	}
	friendMap := make(map[string]bool)
	friendMap[pubkey] = true
	for _, item := range friendItemList {
		friendMap[item.TargetPubkey] = true
	}

	// 4. Get the interaction information in batch
	interactionMap, err := s.PostsRepo.GetBatchPostInteractions(ctx, posts)
	if err != nil {
		log.Warnf("user posts: failed to get the interactions of %d posts of %s, answering the posts without them: %v",
			len(posts), logmask.Pubkey(targetPubkey), err)
		interactionMap = map[string][]*modelGorm.PostInteraction{}
	}

	// 5. Convert to the response format
	postList := make([]res.SquarePost, 0)
	for _, post := range posts {
		// Convert the media list
		mediaList := make([]res.SquareMediaItem, 0)
		for _, media := range post.MediaList {
			item := res.SquareMediaItem{Type: media.Type}
			switch media.Type {
			case constant.MediaTypeImage:
				imageData := res.ImageData{
					URL:       media.URL,
					Thumbnail: media.Thumbnail,
				}
				if media.Width != nil {
					imageData.Width = *media.Width
				}
				if media.Height != nil {
					imageData.Height = *media.Height
				}
				item.Content = &imageData

			case constant.MediaTypeVideo:
				videoData := res.VideoData{
					URL:       media.URL,
					Duration:  convertDuration(media.Duration),
					Cover:     getCoverURLForSquare(media),
					Thumbnail: media.Thumbnail,
				}
				if media.Width != nil {
					videoData.Width = *media.Width
				}
				if media.Height != nil {
					videoData.Height = *media.Height
				}
				item.Content = &videoData

			case constant.MediaTypeAudio:
				item.Content = &res.AudioData{
					URL:      media.URL,
					Duration: convertDuration(media.Duration),
				}

			default:
				continue
			}
			mediaList = append(mediaList, item)
		}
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
		// If post.ArticleInfo is nil, articleInfoPtr2 stays nil

		interactions := interactionMap[post.EventID]
		likesCount, repliesCount := int64(0), int64(0)
		likeList := make([]res.LikeItem, 0)
		replyList := make([]res.SquareReplyItem, 0)
		interactionAuthorMap := make(map[string]string)
		for _, it := range interactions {
			interactionAuthorMap[it.EventID] = it.AuthorPubkey
		}

		for _, it := range interactions {
			switch it.Type {
			case "like":
				_, ok := friendMap[it.AuthorPubkey]
				if !ok && !isSelf {
					continue
				}
				likeItem := res.LikeItem{
					LikeID:       it.EventID,
					AuthorPubkey: it.AuthorPubkey,
					PublishedAt:  it.InteractedAt,
				}
				likeList = append(likeList, likeItem)
				likesCount++
			case "comment":
				_, ok := friendMap[it.AuthorPubkey]
				if !ok && !isSelf {
					continue
				}
				if it.ParentEventID != nil {
					replyToPubkey, ok := interactionAuthorMap[*it.ParentEventID]
					if !ok {
						continue
					}
					_, ok = friendMap[replyToPubkey]
					if !ok && !isSelf {
						continue
					}
				}

				reply := res.SquareReplyItem{
					ReplyID:       it.EventID,
					AuthorPubkey:  it.AuthorPubkey,
					ReplyToPubkey: "",
					Content:       "",
					MediaList:     []res.SquareMediaItem{},
					PublishedAt:   it.InteractedAt,
				}
				if it.Content != nil {
					reply.Content = *it.Content
				}
				if it.ParentEventID == nil {
					reply.ReplyToPubkey = ""
				} else {
					authorPubkey, ok := interactionAuthorMap[*it.ParentEventID]
					if !ok {
						reply.ReplyToPubkey = ""
					}
					reply.ReplyToPubkey = authorPubkey
				}

				commentMediaList := it.MediaList

				var replyMediaList []res.SquareMediaItem
				for _, media := range commentMediaList {
					item := res.SquareMediaItem{Type: media.Type}
					switch media.Type {
					case constant.MediaTypeImage:
						imageData := res.ImageData{
							URL:       media.URL,
							Thumbnail: media.Thumbnail,
						}
						if media.Width != nil {
							imageData.Width = *media.Width
						}
						if media.Height != nil {
							imageData.Height = *media.Height
						}
						item.Content = &imageData

					case constant.MediaTypeVideo:
						videoData := res.VideoData{
							URL:       media.URL,
							Duration:  convertDuration(media.Duration),
							Cover:     getCoverURLForSquare(media),
							Thumbnail: media.Thumbnail,
						}
						if media.Width != nil {
							videoData.Width = *media.Width
						}
						if media.Height != nil {
							videoData.Height = *media.Height
						}
						item.Content = &videoData

					case constant.MediaTypeAudio:
						item.Content = &res.AudioData{
							URL:      media.URL,
							Duration: convertDuration(media.Duration),
						}

					default:
						continue
					}
					reply.MediaList = append(replyMediaList, item)
				}
				repliesCount++
				replyList = append(replyList, reply)
			}
		}
		if len(likeList) > 100 {
			likeList = likeList[:100]
		}
		if len(replyList) > 100 {
			replyList = replyList[:100]
		}

		postList = append(postList, res.SquarePost{
			PostID:       post.EventID,
			AuthorPubkey: post.AuthorPubkey,
			Content:      post.Content,
			ArticleInfo:  articleInfoPtr,
			MediaList:    mediaList,
			LikeList:     likeList,
			LikesCount:   likesCount,
			ReplyList:    replyList,
			RepliesCount: repliesCount,
			PublishedAt:  post.PublishedAt,
		})
	}

	// 6. Build the response
	responseData := &res.SquareFeedPage{
		MomentsUserSetting: momentsUserSettingObj,
		PostList:           postList,
	}

	return responseData, nil
}

// GetMomentsPreview gets the Moments preview information
func (s *SquareService) GetMomentsPreview(ctx *apicontext.ApiContext, pubkey, targetPubkey string) (*res.MomentsPreview, error) {
	ctx.Trace()
	var posts []modelGorm.Post
	var err error
	// 1. Check whether it is the user themself
	if targetPubkey == pubkey {
		// A user can see their own preview; get the latest posts
		posts, err = s.PostsRepo.GetUserPosts(ctx, targetPubkey, 5, "", "", 0, true)
		if err != nil {
			log.Warnf("preview: failed to get own posts of %s, answering an empty preview: %v", logmask.Pubkey(targetPubkey), err)
			return &res.MomentsPreview{
				MediaList: []res.MediaItem{},
			}, nil
		}

		return s.extractPreviewMedia(posts), nil
	}

	// 2. Check whether the other party has blocked you
	relation, err := s.RelationsRepo.FindRelation(ctx, targetPubkey, pubkey)
	if err != nil {
		// Unchanged behaviour: a failed lookup is answered like a block (empty preview)
		log.Warnf("preview: failed to get the relation of %s to %s, answering an empty preview: %v",
			logmask.Pubkey(targetPubkey), logmask.Pubkey(pubkey), err)
	}
	if err != nil || (relation != nil && relation.IsBlock) {
		return &res.MomentsPreview{
			MediaList: []res.MediaItem{},
		}, nil
	}

	// 3. Check the access permission
	isMutualFriend := false
	fromTarget := s.hasFriendAccess(ctx, targetPubkey, pubkey)
	fromVisitor := s.hasFriendAccess(ctx, pubkey, targetPubkey)
	isMutualFriend = fromTarget && fromVisitor

	privacy, err := s.PrivacyService.GetPrivacySettings(ctx, targetPubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("preview: %w", err))
	}
	if isMutualFriend {
		// 4. A friend; get the preview content
		posts, err = s.PostsRepo.GetUserPosts(ctx, targetPubkey, 5, "", "", privacy.DefaultFriendsViewScope, true)
		if err != nil {
			log.Warnf("preview: failed to get posts of %s for a mutual friend, answering an empty preview: %v", logmask.Pubkey(targetPubkey), err)
			return &res.MomentsPreview{
				MediaList: []res.MediaItem{},
			}, nil
		}
	} else {
		// 5. Not a friend
		if !privacy.StrangersCanViewLastTen {
			// Strangers cannot view
			return &res.MomentsPreview{
				MediaList: []res.MediaItem{},
			}, nil
		}
		// If strangers are allowed to view, GetUserPosts can limit internally to the last 10
		posts, err = s.PostsRepo.GetStrangerPosts(ctx, targetPubkey, 10, privacy.DefaultFriendsViewScope, true)
		if err != nil {
			return nil, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("preview: get recent posts of %s for a stranger: %w", logmask.Pubkey(targetPubkey), err))
		}
	}

	return s.extractPreviewMedia(posts), nil
}

// extractPreviewMedia extracts the latest 4 images / videos from the post list (in descending time order, de-duplicated)
func (s *SquareService) extractPreviewMedia(posts []modelGorm.Post) *res.MomentsPreview {
	previewMediaList := make([]res.MediaItem, 0, 4)
	seenURLs := make(map[string]bool) // used for de-duplication

	// Iterate over the posts in descending time order, aggregating all images / videos
	for _, post := range posts {
		if len(previewMediaList) >= 4 {
			break
		}
		// Iterate over the media of each post
		for _, media := range post.MediaList {
			if len(previewMediaList) >= 4 {
				break
			}

			// Handle only images and videos, with URL de-duplication
			if (media.Type == 1 || media.Type == 2) && !seenURLs[media.URL] {
				seenURLs[media.URL] = true

				mediaContent := res.MediaContent{
					URL: media.URL,
				}

				// Set different fields according to the type
				switch media.Type {
				case constant.MediaTypeImage:
					if media.Width != nil {
						mediaContent.Width = media.Width
					}
					if media.Height != nil {
						mediaContent.Height = media.Height
					}
				case constant.MediaTypeVideo:
					if media.Width != nil {
						mediaContent.Width = media.Width
					}
					if media.Height != nil {
						mediaContent.Height = media.Height
					}
					if media.Duration != nil {
						mediaContent.Duration = media.Duration
					}
					if media.Cover != "" {
						mediaContent.Cover = media.Cover
					}
				}

				if media.Thumbnail != "" {
					mediaContent.Thumbnail = media.Thumbnail
				}

				previewMediaItem := res.MediaItem{
					Type:    media.Type,
					Content: mediaContent,
				}

				previewMediaList = append(previewMediaList, previewMediaItem)
			}
		}
	}

	return &res.MomentsPreview{
		MediaList: previewMediaList,
	}
}

func (s *SquareService) hasFriendAccess(ctx *apicontext.ApiContext, fromPubkey, toPubkey string) bool {
	ctx.Trace()
	relation, err := s.RelationsRepo.FindRelation(ctx, fromPubkey, toPubkey)
	if err != nil {
		// Unchanged behaviour: a failed lookup counts as no friend access
		log.Warnf("failed to get the relation of %s to %s, treated as no friend access: %v",
			logmask.Pubkey(fromPubkey), logmask.Pubkey(toPubkey), err)
	}
	return err == nil && relation != nil && relation.IsFriend && !relation.IsBlock
}
