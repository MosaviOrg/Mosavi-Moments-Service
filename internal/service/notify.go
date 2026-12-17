package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/notification"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/encrypt"
	"gorm.io/gorm"
)

type NotifyService struct {
	Config            config.Env
	NotifyRepo        *repo.NotifyRepo
	RelationsRepo     *repo.RelationsRepo
	PostsRepo         *repo.PostsRepo
	SwitchboardClient *SwitchboardClient
}

func NewNotifyService(
	config config.Env,
	notifyRepo *repo.NotifyRepo,
	relationsRepo *repo.RelationsRepo,
	postsRepo *repo.PostsRepo,
	switchboardClient *SwitchboardClient,
) *NotifyService {
	return &NotifyService{
		Config:            config,
		NotifyRepo:        notifyRepo,
		RelationsRepo:     relationsRepo,
		PostsRepo:         postsRepo,
		SwitchboardClient: switchboardClient,
	}
}

// HandleOnlineTrigger handles the user online status report. It writes one INFO summary per processed trigger; a
// failure is returned (xerror.ErrNotifyProcessFailed carrying the cause) and logged once by the caller.
func (s *NotifyService) HandleOnlineTrigger(
	ctx *apicontext.ApiContext,
	request *req.OnlineTriggerRequest,
) error {
	ctx.Trace()
	start := time.Now()
	maskedPubkey := logmask.Pubkey(request.Pubkey)

	// 1. Check for duplicate requests
	isDuplicate, err := s.NotifyRepo.IsRecentTrigger(ctx, request.Pubkey)
	if err != nil {
		// On error, continue processing so that Redis problems do not affect the main flow
		log.Warnf("online trigger: duplicate check failed, processing anyway: pubkey=%s: %v", maskedPubkey, err)
	} else if isDuplicate {
		log.Debugf("online trigger: duplicate for pubkey %s, ignored", maskedPubkey)
		return nil // idempotent handling; return success
	}

	// 2. Record this trigger
	if err := s.NotifyRepo.RecordTrigger(ctx, request.Pubkey); err != nil {
		// A recording failure does not affect the main flow; continue processing
		log.Warnf("online trigger: recording the trigger failed, continuing: pubkey=%s: %v", maskedPubkey, err)
	}

	// 3. Process the online status business logic
	result, err := s.processOnlineStatus(ctx, request.Pubkey)
	if err != nil {
		return xerror.Wrap(xerror.ErrNotifyProcessFailed, err)
	}

	log.Infof("online trigger processed: pubkey=%s, notifications=%d, pushed=%t, duration=%s",
		maskedPubkey, result.notifications, result.pushed, time.Since(start))
	return nil
}

// onlineStatusResult is what processOnlineStatus did, for the summary line of the trigger.
type onlineStatusResult struct {
	notifications int  // notifications left after filtering
	pushed        bool // the notifications were handed to the push stream
}

// processOnlineStatus processes the online status business logic
func (s *NotifyService) processOnlineStatus(ctx *apicontext.ApiContext, pubkey string) (onlineStatusResult, error) {
	// Follow-up flow as described in the API document:
	// 1. Check the user's unread interaction notifications (such as likes, comments, follows)
	// 2. If there are messages to push, send notification messages to the user's client through the switchboard WebSocket
	var result onlineStatusResult

	log.Debugf("checking unread notifications for pubkey %s", logmask.Pubkey(pubkey))

	// 1. Query the user's unread interaction notifications
	unreadNotifications, err := s.NotifyRepo.GetUnreadNotifications(ctx, pubkey)
	if err != nil {
		return result, fmt.Errorf("failed to get unread notifications: %w", err)
	}

	// 2. Get the unread notifications of the posts the user has interacted with
	interactedPostsNotifications, interactedPostMap, err := s.getUnreadNotificationsFromInteractedPosts(ctx, pubkey)
	if err != nil {
		log.Warnf("online trigger: getting notifications of interacted posts failed, skipped: pubkey=%s: %v", logmask.Pubkey(pubkey), err)
		// Do not interrupt the main flow; continue processing
	} else {
		unreadNotifications = append(unreadNotifications, interactedPostsNotifications...)
	}

	userPosts, err := s.PostsRepo.GetUserPostsContentWithinYears(ctx.Context, pubkey, 5)
	if err != nil {
		return result, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get the user's posts: %w", err))
	}
	userPostMap := make(map[string]*modelGorm.Post, len(userPosts))
	for i := range userPosts {
		userPostMap[userPosts[i].EventID] = &userPosts[i]
	}

	mergedPostMap := s.mergePostMaps(userPostMap, interactedPostMap)

	// 3. De-duplicate the merged notifications
	originalCount := len(unreadNotifications)
	unreadNotifications = s.deduplicateNotifications(unreadNotifications)
	if originalCount > len(unreadNotifications) {
		log.Debugf("deduplicated %d notifications from %d total for %s",
			originalCount-len(unreadNotifications), originalCount, logmask.Pubkey(pubkey))
	}
	// Friend relation filter
	friendItemList, _, err := s.RelationsRepo.GetFriendsList(ctx, pubkey, 0, 0)
	if err != nil {
		return result, xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("get the friend list: %w", err))
	}
	var friendList []string
	for _, item := range friendItemList {
		friendList = append(friendList, item.TargetPubkey)
	}

	processedNotifications := s.processNotifications(ctx, unreadNotifications, friendList, mergedPostMap, pubkey)
	result.notifications = len(processedNotifications)

	// 4. If there are unread notifications, push them through the switchboard WebSocket
	if len(processedNotifications) > 0 {
		if err := s.forwardNotifications(ctx, pubkey, processedNotifications); err != nil {
			// A notification push failure should not affect the main flow; only log a warning
			log.Warnf("online trigger: pushing %d notifications failed: pubkey=%s: %v",
				len(processedNotifications), logmask.Pubkey(pubkey), err)
		} else {
			result.pushed = true
		}
	}

	return result, nil
}

// getUnreadNotificationsFromInteractedPosts gets the unread notifications of the posts the user has interacted with
func (s *NotifyService) getUnreadNotificationsFromInteractedPosts(ctx *apicontext.ApiContext, pubkey string) ([]notification.ItemNotification, map[string]*modelGorm.Post, error) {
	ctx.Trace()

	// Get the time point at which the user last entered Moments
	lastEnterTime, err := s.NotifyRepo.GetFirstEnterTime(ctx, pubkey)
	if err != nil {
		log.Warnf("online trigger: getting the last enter time failed, using 3 days ago: pubkey=%s: %v",
			logmask.Pubkey(pubkey), err)
		lastEnterTime = time.Now().AddDate(0, 0, -3).UnixMilli()
	}
	nowMs := time.Now().UnixMilli()

	log.Debugf("checking interactions since %d for %s", lastEnterTime, logmask.Pubkey(pubkey))

	// 1. Get the list of posts the user has interacted with (last 5 years)
	interactedPostIDsSlice, interactedPostMap, err := s.PostsRepo.GetUserInteractedPostsWithinYears(ctx.Context, pubkey, 5)
	if err != nil {
		log.Warnf("online trigger: getting the posts the user interacted with failed, skipped: pubkey=%s: %v",
			logmask.Pubkey(pubkey), err)
		return []notification.ItemNotification{}, map[string]*modelGorm.Post{}, nil
	}

	if len(interactedPostIDsSlice) == 0 {
		log.Debugf("user %s has no interacted posts", logmask.Pubkey(pubkey))
		return []notification.ItemNotification{}, map[string]*modelGorm.Post{}, nil
	}

	// 3) Directly batch-query the new interactions of these root posts in [lastEnterTime, now]
	interactions, err := s.PostsRepo.GetPostsInteractionsForSetInRange(
		ctx, interactedPostIDsSlice, lastEnterTime, nowMs, "",
	)
	if err != nil || len(interactions) == 0 {
		return nil, map[string]*modelGorm.Post{}, err
	}

	var allNotifications []notification.ItemNotification
	allNotifications, err = s.buildNotificationsForInteractedPost(ctx, pubkey, interactions)
	if err != nil {
		log.Warnf("online trigger: building notifications of interacted posts failed, skipped: pubkey=%s: %v",
			logmask.Pubkey(pubkey), err)
		return []notification.ItemNotification{}, map[string]*modelGorm.Post{}, nil
	}

	log.Debugf("found %d notifications from %d interacted posts for user %s",
		len(allNotifications), len(interactedPostIDsSlice), logmask.Pubkey(pubkey))

	return allNotifications, interactedPostMap, nil
}

// buildNotificationsForInteractedPost builds the new-interaction notifications of a specific post the user has interacted with
func (s *NotifyService) buildNotificationsForInteractedPost(
	ctx *apicontext.ApiContext,
	userPubkey string,
	postInteractions []modelGorm.PostInteraction,
) ([]notification.ItemNotification, error) {
	ctx.Trace()

	var notifications []notification.ItemNotification
	// Filter out the interactions after the given time that are not the user's own
	for _, interaction := range postInteractions {
		// Skip the user's own interactions
		if interaction.AuthorPubkey == userPubkey {
			continue
		}

		// Build the notification
		switch interaction.Type {
		case constant.InteractionTypeLike:
			likeNotification := &notification.LikeNotification{
				LikeID:         interaction.EventID,
				AuthorPubkey:   interaction.AuthorPubkey,
				IsSelfInvolved: true, // marks a post the user has interacted with
				PublishedAt:    interaction.InteractedAt,
			}
			if interaction.DeletedAt != nil {
				// Likes that were finally cancelled need not be counted
				continue
			}
			notifications = append(notifications, notification.ItemNotification{
				Type:   "like",
				PostID: interaction.RootPostID,
				Like:   likeNotification,
			})

		case constant.InteractionTypeReply:
			content := ""
			if interaction.Content != nil {
				content = *interaction.Content
			}
			var replyToPubkey string
			if interaction.ParentPubkey != nil {
				replyToPubkey = *interaction.ParentPubkey
			}
			replyNotification := &notification.ReplyNotification{
				ReplyID:        interaction.EventID,
				AuthorPubkey:   interaction.AuthorPubkey,
				Content:        content,
				ReplyToPubkey:  replyToPubkey,
				MediaList:      s.convertMediaListToResponse(interaction.MediaList),
				IsSelfInvolved: true, // marks a post the user has interacted with
				PublishedAt:    interaction.InteractedAt,
			}
			if interaction.DeletedAt != nil {
				replyNotification.DeletedAt = interaction.DeletedAt
			}
			notifications = append(notifications, notification.ItemNotification{
				Type:   "reply",
				PostID: interaction.RootPostID,
				Reply:  replyNotification,
			})
		}
	}

	return notifications, nil
}

// forwardNotifications forwards notifications through the switchboard WebSocket
func (s *NotifyService) forwardNotifications(ctx *apicontext.ApiContext, pubkey string, notifications []notification.ItemNotification) error {
	ctx.Trace()

	if len(notifications) == 0 {
		log.Debugf("no notifications to forward for %s", logmask.Pubkey(pubkey))
		return nil
	}

	forwardJSON, err := json.Marshal(notification.ForwardData{SquareFeedMsg: notifications})
	if err != nil {
		return err
	}
	encryptedData, err := encrypt.HybridEncryptAES(forwardJSON, pubkey, s.Config)
	if err != nil {
		return err
	}

	// Build the forward request
	forwardEncryptRequest := notification.EncryptForwardNotification{
		Category:      "moments",
		ForwardData:   encryptedData.Body.CT,
		EncryptKey:    encryptedData.Header.EK,
		TargetPubkeys: []string{pubkey},
	}

	if s.SwitchboardClient == nil {
		return fmt.Errorf("switchboard ws client not initialized")
	}
	payloadData, err := json.Marshal(encryptedData.Body.CT)
	if err != nil {
		return fmt.Errorf("failed to marshal encrypted data: %w", err)
	}
	if err := s.SwitchboardClient.SendForward(ctx.Context, forwardEncryptRequest.Category, forwardEncryptRequest.TargetPubkeys, forwardEncryptRequest.EncryptKey, payloadData); err != nil {
		return fmt.Errorf("switchboard ws forward failed: %w", err)
	}

	log.Debugf("forwarded %d notifications to %s, plain_bytes=%d", len(notifications), logmask.Pubkey(pubkey), len(forwardJSON))
	return nil
}

// forwardNotification forwards a notification through the switchboard WebSocket
func (s *NotifyService) forwardNotification(ctx *apicontext.ApiContext, notify *notification.ForwardNotification) error {
	ctx.Trace()

	if notify == nil {
		return fmt.Errorf("notification is empty")
	}

	plain, err := json.Marshal(notify.ForwardData)
	if err != nil {
		return fmt.Errorf("failed to marshal ForwardData: %w", err)
	}
	category := notify.Category
	if category == "" {
		category = "moments"
	}

	semaphore := make(chan struct{}, s.Config.Basic.MaxForwardConcurrency)

	var wg sync.WaitGroup
	var mu sync.Mutex
	failures := make([]string, 0, len(notify.TargetPubkeys))
	// The per-target failures are returned as one error and logged once by the caller.
	fail := func(pk, step string, err error) {
		reason := fmt.Sprintf("%s: %s", logmask.Pubkey(pk), step)
		if err != nil {
			reason += ": " + err.Error()
		}
		mu.Lock()
		failures = append(failures, reason)
		mu.Unlock()
	}
	bind := log.CaptureTrace()

	for _, pubkey := range notify.TargetPubkeys {
		pk := pubkey
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer bind()()
			defer func() {
				if r := recover(); r != nil {
					log.RecoveredPanic("notification forward", r)
					fail(pk, "panic", nil)
				}
			}()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			// Encrypt
			encryptedData, encryptErr := encrypt.HybridEncryptAES(plain, pk, s.Config)
			if encryptErr != nil {
				fail(pk, "encrypt", encryptErr)
				return
			}
			if s.SwitchboardClient == nil {
				fail(pk, "ws_missing", nil)
				return
			}

			payloadData, mErr := json.Marshal(encryptedData.Body.CT)
			if mErr != nil {
				fail(pk, "encrypt_data_marshal", mErr)
				return
			}

			if err := s.SwitchboardClient.SendForward(ctx.Context, category, []string{pk}, encryptedData.Header.EK, payloadData); err != nil {
				fail(pk, "ws_send", err)
				return
			}

			log.Debugf("forwarded notification to %s, cipher_bytes=%d", logmask.Pubkey(pk), len(encryptedData.Body.CT))
		}()
	}

	wg.Wait()

	if len(failures) > 0 {
		return fmt.Errorf("forwardNotification: forward failed for %d/%d pubkeys: %s",
			len(failures), len(notify.TargetPubkeys), strings.Join(failures, ", "))
	}
	log.Debugf("forwarded to %d pubkeys", len(notify.TargetPubkeys))
	return nil
}

// processNotifications processes the notification list: de-duplication, sorting, count limit and other business logic
func (s *NotifyService) processNotifications(
	ctx *apicontext.ApiContext,
	notifications []notification.ItemNotification,
	friendPubkeys []string,
	userPostMap map[string]*modelGorm.Post,
	pubkey string,
) []notification.ItemNotification {
	ctx.Trace()

	if len(notifications) == 0 {
		return notifications
	}

	// 0) Friend set
	friendSet := make(map[string]struct{}, len(friendPubkeys))
	for _, p := range friendPubkeys {
		if p != "" {
			friendSet[p] = struct{}{}
		}
	}

	// 1) Friend filter: keep only the notifications published by / interacted with by friends
	filtered := make([]notification.ItemNotification, 0, len(notifications))
	for _, n := range notifications {
		actor := s.getNotificationAuthorPubkey(n)
		if actor == "" {
			continue
		}
		isFriendActor := false
		if _, ok := friendSet[actor]; ok {
			isFriendActor = true
		}
		switch n.Type {
		case "reply":
			postPtr, ok := userPostMap[n.PostID]
			if !ok || postPtr == nil {
				// No root post information; it cannot be completed, so skip
				continue
			}
			if !isFriendActor {
				continue
			}
			replyToPubkey := n.Reply.ReplyToPubkey
			isParentPubkeyFriend := false
			if _, ok := friendSet[replyToPubkey]; ok {
				isParentPubkeyFriend = true
			}
			if replyToPubkey == pubkey {
				isParentPubkeyFriend = true
			}
			if replyToPubkey != "" && !isParentPubkeyFriend {
				continue
			}
			rootPost := s.buildNotificationRootPost(postPtr)
			n.Post = rootPost
			filtered = append(filtered, n)
		case "like":
			postPtr, ok := userPostMap[n.PostID]
			if !ok || postPtr == nil {
				// No root post information; it cannot be completed, so skip
				continue
			}
			if !isFriendActor {
				continue
			}
			rootPost := s.buildNotificationRootPost(postPtr)
			n.Post = rootPost
			filtered = append(filtered, n)
		case "post":
			if !isFriendActor {
				continue
			}
			filtered = append(filtered, n)
		default:
			continue
		}
	}
	if len(filtered) == 0 {
		log.Debugf("after friend filter 0/%d retained for user", len(notifications))
		return filtered
	}

	// 2) Sort by time - newest first
	sortedNotifications := s.sortNotificationsByTime(filtered)

	// 3) Limit the count - avoid pushing too many notifications
	limitedNotifications := s.limitNotifications(sortedNotifications, 100)

	log.Debugf("processed %d notifications from %d original for user",
		len(limitedNotifications), len(notifications))

	return limitedNotifications
}

// deduplicateNotifications de-duplicates notifications
func (s *NotifyService) deduplicateNotifications(notifications []notification.ItemNotification) []notification.ItemNotification {
	seen := make(map[string]bool)
	var unique []notification.ItemNotification

	// A deleted post only gets its delete entry: the repo yields both a "post" and a "delete" entry for a deleted
	// post, and the "post" one must not be re-pushed to the client as a new post
	deletedPosts := make(map[string]bool)
	for _, notif := range notifications {
		if notif.Type == "post" && notif.Post != nil && notif.Post.DeletedAt != nil {
			deletedPosts[notif.PostID] = true
		}
	}

	for _, notif := range notifications {
		if notif.Type == "post" && notif.Post != nil && notif.Post.DeletedAt == nil && deletedPosts[notif.PostID] {
			continue
		}
		// Generate the unique key: type + postId + a specific ID
		key := s.generateNotificationKey(notif)
		if !seen[key] {
			seen[key] = true
			unique = append(unique, notif)
		}
	}

	return unique
}

// generateNotificationKey generates the unique key of a notification
func (s *NotifyService) generateNotificationKey(notif notification.ItemNotification) string {
	switch notif.Type {
	case "like":
		if notif.Like != nil {
			if notif.Like.DeletedAt != nil {
				return fmt.Sprintf("cancel_like:%s:%s", notif.PostID, notif.Like.LikeID)
			}
			return fmt.Sprintf("like:%s:%s", notif.PostID, notif.Like.LikeID)
		}
	case "reply":
		if notif.Reply != nil {
			return fmt.Sprintf("reply:%s:%s", notif.PostID, notif.Reply.ReplyID)
		}
	case "post":
		if notif.Post != nil {
			if notif.Post.DeletedAt != nil {
				return fmt.Sprintf("delete_post:%s:%s", notif.PostID, notif.Post.PostID)
			}
			return fmt.Sprintf("post:%s:%s", notif.PostID, notif.Post.PostID)
		}
	}
	// Fallback
	return fmt.Sprintf("%s:%s", notif.Type, notif.PostID)
}

// sortNotificationsByTime sorts notifications by time
func (s *NotifyService) sortNotificationsByTime(notifications []notification.ItemNotification) []notification.ItemNotification {
	// Use a simple bubble sort, in descending order of publishedAt
	sorted := make([]notification.ItemNotification, len(notifications))
	copy(sorted, notifications)

	for i := 0; i < len(sorted); i++ {
		for j := 0; j < len(sorted)-1-i; j++ {
			time1 := s.getNotificationTime(sorted[j])
			time2 := s.getNotificationTime(sorted[j+1])
			if time1 > time2 {
				sorted[j], sorted[j+1] = sorted[j+1], sorted[j]
			}
		}
	}

	return sorted
}

// getNotificationTime gets the notification time
func (s *NotifyService) getNotificationTime(notif notification.ItemNotification) int64 {
	switch notif.Type {
	case "like":
		if notif.Like != nil && notif.Like.PublishedAt != 0 {
			return notif.Like.PublishedAt
		}
		if notif.Like != nil && notif.Like.DeletedAt != nil {
			return *notif.Like.DeletedAt
		}
	case "reply":
		if notif.Reply != nil && notif.Reply.PublishedAt != 0 {
			return notif.Reply.PublishedAt
		}
		if notif.Reply != nil && notif.Reply.DeletedAt != nil {
			return *notif.Reply.DeletedAt
		}
	case "post":
		if notif.Post != nil && notif.Post.PublishedAt != 0 {
			return notif.Post.PublishedAt
		}
		if notif.Post != nil && notif.Post.DeletedAt != nil {
			return *notif.Post.DeletedAt
		}
	}
	return 0
}

// getNotificationAuthorPubkey returns the pubkey of the "publisher / interacting user" that triggered the notification
func (s *NotifyService) getNotificationAuthorPubkey(n notification.ItemNotification) string {
	switch n.Type {
	case "like":
		if n.Like != nil {
			return n.Like.AuthorPubkey
		}
	case "reply":
		if n.Reply != nil {
			return n.Reply.AuthorPubkey
		}
	case "post":
		if n.Post != nil {
			return n.Post.AuthorPubkey
		}
	}
	return ""
}

// limitNotifications limits the number of notifications
func (s *NotifyService) limitNotifications(notifications []notification.ItemNotification, maxCount int) []notification.ItemNotification {
	if len(notifications) <= maxCount {
		return notifications
	}
	return notifications[:maxCount]
}

// checkUsersInteractedWithPost checks which users in the user list have interacted with the original post
// Returns the pubkey list of the users who have participated
// Three forms of participation: 1. being the author of the original post; 2. having liked the original post; 3. having commented on the original post
func (s *NotifyService) checkUsersInteractedWithPost(ctx *apicontext.ApiContext, userPubkeys []string, rootPostID string) ([]string, error) {
	ctx.Trace()

	if len(userPubkeys) == 0 || rootPostID == "" {
		return []string{}, nil
	}

	var interactedUsers []string
	userMap := make(map[string]bool)

	// 1. Get the original post information to check the author
	post, err := s.PostsRepo.GetPostByID(ctx.Context, rootPostID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.Debugf("root post %s not found, author not checked", rootPostID)
		} else {
			log.Warnf("notification: getting root post %s failed, author not checked: %v", rootPostID, err)
		}
	} else if post != nil {
		// Check whether any user is the author of the original post
		for _, userPubkey := range userPubkeys {
			if userPubkey == post.AuthorPubkey {
				if !userMap[userPubkey] {
					userMap[userPubkey] = true
					interactedUsers = append(interactedUsers, userPubkey)
				}
			}
		}
	}

	// 2. Get all interaction records of the original post (within 5 years)
	postInteractions, err := s.PostsRepo.GetPostInteractionsWithinYears(ctx.Context, rootPostID, 5, 0, 0)
	if err != nil {
		return interactedUsers, fmt.Errorf("get interactions of post %s: %w", rootPostID, err)
	}

	// 3. Filter out the interaction records that are not deleted
	var activeInteractions []modelGorm.PostInteraction
	for _, interaction := range postInteractions.Interactions {
		if interaction.DeletedAt == nil {
			activeInteractions = append(activeInteractions, interaction)
		}
	}

	log.Debugf("filtered %d active interactions from %d total for post %s",
		len(activeInteractions), len(postInteractions.Interactions), rootPostID)

	// 4. Extract the list of interacting users of this post
	interactionUserMap := make(map[string]bool)
	for _, interaction := range activeInteractions {
		if interaction.AuthorPubkey != "" {
			interactionUserMap[interaction.AuthorPubkey] = true
		}
	}

	log.Debugf("found %d unique users who interacted with post %s",
		len(interactionUserMap), rootPostID)

	// 5. Check whether the target users are in the interacting user list
	for _, userPubkey := range userPubkeys {
		if interactionUserMap[userPubkey] {
			// This user has interacted (like or comment)
			if !userMap[userPubkey] {
				userMap[userPubkey] = true
				interactedUsers = append(interactedUsers, userPubkey)
			}
		}
	}

	log.Debugf("found %d/%d users who interacted with post %s",
		len(interactedUsers), len(userPubkeys), rootPostID)

	return interactedUsers, nil
}

// ProcessNotification actively pushes notifications for post / interaction updates
func (s *NotifyService) ProcessNotification(ctx *apicontext.ApiContext, interaction *modelGorm.PostInteraction, post *modelGorm.Post, method string) {
	ctx.Trace()
	startTime := time.Now()

	// Record the basic information of the function call
	var interactionInfo, postInfo string
	if interaction != nil {
		interactionInfo = fmt.Sprintf("type=%s, eventID=%s, authorPubkey=%s, rootPostID=%s",
			interaction.Type, interaction.EventID, logmask.Pubkey(interaction.AuthorPubkey), interaction.RootPostID)
	} else {
		interactionInfo = "nil"
	}
	if post != nil {
		postInfo = fmt.Sprintf("eventID=%s, authorPubkey=%s", post.EventID, logmask.Pubkey(post.AuthorPubkey))
	} else {
		postInfo = "nil"
	}

	log.Debugf("notification fan-out: method=%s, requestID=%s, interaction=[%s], post=[%s]",
		method, ctx.TraceId, interactionInfo, postInfo)

	if interaction != nil && post == nil {
		log.Warnf("notification skipped: interaction without its root post: method=%s, interaction=[%s]",
			method, interactionInfo)
		return
	}

	// 0. Permission check: get the pubkey list of the friends of the post creator
	log.Debugf("collecting friends list for notification targets")
	friendsStartTime := time.Now()
	var friendList []string

	if interaction != nil {
		log.Debugf("getting friends for interaction - rootPubkey=%s, authorPubkey=%s",
			logmask.Pubkey(interaction.RootPubkey), logmask.Pubkey(interaction.AuthorPubkey))

		friendItemRootList, _, err := s.RelationsRepo.GetFriendsList(ctx, interaction.RootPubkey, 0, 0)
		if err != nil {
			log.Errorf("notification fan-out failed: get friends of rootPubkey=%s, interaction=%s, method=%s: %v",
				logmask.Pubkey(interaction.RootPubkey), interaction.EventID, method, err)
			return
		}
		log.Debugf("found %d friends for rootPubkey=%s",
			len(friendItemRootList), logmask.Pubkey(interaction.RootPubkey))

		friendItemAuthorList, _, err := s.RelationsRepo.GetFriendsList(ctx, interaction.AuthorPubkey, 0, 0)
		if err != nil {
			log.Errorf("notification fan-out failed: get friends of authorPubkey=%s, interaction=%s, method=%s: %v",
				logmask.Pubkey(interaction.AuthorPubkey), interaction.EventID, method, err)
			return
		}
		log.Debugf("found %d friends for authorPubkey=%s",
			len(friendItemAuthorList), logmask.Pubkey(interaction.AuthorPubkey))

		var friendItemParentList []modelGorm.Relation
		if interaction.ParentPubkey != nil {
			friendItemParentList, _, err = s.RelationsRepo.GetFriendsList(ctx, *interaction.ParentPubkey, 0, 0)
			if err != nil {
				log.Errorf("notification fan-out failed: get friends of parentPubkey=%s, interaction=%s, method=%s: %v",
					logmask.Pubkey(*interaction.ParentPubkey), interaction.EventID, method, err)
				return
			}
			log.Debugf("found %d friends for parentPubkey=%s",
				len(friendItemParentList), logmask.Pubkey(*interaction.ParentPubkey))
		}

		common := s.intersectByFriendPubkey(friendItemRootList, friendItemAuthorList, friendItemParentList)
		log.Debugf("found %d common friends between root and author and parent", len(common))

		for _, p := range common {
			friendList = append(friendList, p)
		}
		if interaction.ParentPubkey != nil {
			for _, i := range friendItemRootList {
				if i.TargetPubkey == *interaction.ParentPubkey {
					friendList = append(friendList, *interaction.ParentPubkey)
					log.Debugf("added parent pubkey=%s to friendList", logmask.Pubkey(*interaction.ParentPubkey))
				}
			}
		}
		friendList = append(friendList, interaction.RootPubkey)
		friendList = append(friendList, interaction.AuthorPubkey)
		log.Debugf("added root and author pubkeys to friendList")
	}

	if interaction == nil && post != nil {
		log.Debugf("getting friends for post authorPubkey=%s", logmask.Pubkey(post.AuthorPubkey))

		friendItemList, _, err := s.RelationsRepo.GetFriendsList(ctx, post.AuthorPubkey, 0, 0)
		if err != nil {
			log.Errorf("notification fan-out failed: get friends of post authorPubkey=%s, post=%s, method=%s: %v",
				logmask.Pubkey(post.AuthorPubkey), post.EventID, method, err)
			return
		}
		log.Debugf("found %d friends for post author", len(friendItemList))

		for _, item := range friendItemList {
			friendList = append(friendList, item.TargetPubkey)
		}
		friendList = append(friendList, post.AuthorPubkey)
		log.Debugf("added post author to friendList")
	}

	friendsDuration := time.Since(friendsStartTime)
	log.Debugf("collected %d total friends in %v", len(friendList), friendsDuration)
	// De-duplicate friendList
	log.Debugf("deduplicating friendList from %d to unique pubkeys", len(friendList))
	uniquePubkeyMap := make(map[string]struct{})
	for _, p := range friendList {
		if p != "" {
			uniquePubkeyMap[p] = struct{}{}
		}
	}
	log.Debugf("deduplicated to %d unique pubkeys", len(uniquePubkeyMap))

	if len(uniquePubkeyMap) == 0 {
		log.Debugf("no unique pubkeys found after deduplication, exiting")
		return
	}

	// Online check
	log.Debugf("checking online status for %d unique pubkeys", len(uniquePubkeyMap))
	onlineCheckStartTime := time.Now()
	var onlinePubkeys []string
	// One line per fan-out for the failed checks (a Redis outage fails all of them), not one per friend
	var onlineCheckFailures int
	var firstOnlineCheckErr error
	var firstOnlineCheckPubkey string
	for p := range uniquePubkeyMap {
		isOnline, err := s.NotifyRepo.IsOnline(ctx, p)
		if err != nil {
			onlineCheckFailures++
			if firstOnlineCheckErr == nil {
				firstOnlineCheckErr, firstOnlineCheckPubkey = err, p
			}
			continue
		}
		if isOnline {
			onlinePubkeys = append(onlinePubkeys, p)
			log.Debugf("pubkey %s is online", logmask.Pubkey(p))
		} else {
			log.Debugf("pubkey %s is offline", logmask.Pubkey(p))
		}
	}
	if onlineCheckFailures > 0 {
		logOnlineCheck := log.Warnf // some targets were checked: degraded
		if onlineCheckFailures == len(uniquePubkeyMap) {
			logOnlineCheck = log.Errorf // no target could be checked: nothing is pushed
		}
		logOnlineCheck("notification fan-out: online check failed for %d of %d targets, skipped: method=%s, event=%s, first pubkey=%s: %v",
			onlineCheckFailures, len(uniquePubkeyMap), method, fanOutEventID(interaction, post),
			logmask.Pubkey(firstOnlineCheckPubkey), firstOnlineCheckErr)
	}
	onlineCheckDuration := time.Since(onlineCheckStartTime)
	log.Debugf("found %d/%d online users in %v",
		len(onlinePubkeys), len(uniquePubkeyMap), onlineCheckDuration)

	if len(onlinePubkeys) == 0 {
		log.Debugf("no online targets to notify, exiting")
		return
	}

	log.Debugf("preparing to build notifications")
	notificationBuildStartTime := time.Now()
	forwardNotificationPubkeyMap := make(map[string]*notification.ForwardNotification)

	// Push the notification of a newly published post
	if post != nil {
		log.Debugf("building post notification for eventID=%s, method=%s",
			post.EventID, method)

		// Construct ForwardNotification
		notifyForward := &notification.ForwardNotification{
			Category: "moments",
			ForwardData: notification.ForwardData{
				SquareFeedMsg: make([]notification.ItemNotification, 0),
			},
		}

		notifyPost := s.buildPostNotification(post, method)
		if notifyPost != nil {
			notifyForward.ForwardData.SquareFeedMsg = append(notifyForward.ForwardData.SquareFeedMsg, notification.ItemNotification{
				Type:   "post",
				PostID: post.EventID,
				Post:   notifyPost,
			})
			log.Debugf("built post notification successfully")
		} else {
			log.Warnf("failed to build post notification for eventID=%s", post.EventID)
		}

		if len(notifyForward.ForwardData.SquareFeedMsg) == 0 {
			// Only after the WARN above
			log.Debugf("no valid notifications built for post %s, method=%s, exiting", post.EventID, method)
			return
		}

		// Construct forwardNotificationPubkeyMap for each user
		log.Debugf("creating individual notifications for %d online users", len(onlinePubkeys))
		for _, p := range onlinePubkeys {
			nf := new(notification.ForwardNotification)
			*nf = *notifyForward
			nf.TargetPubkeys = append([]string{}, p)
			nf.ForwardData.SquareFeedMsg = append(
				[]notification.ItemNotification(nil),
				notifyForward.ForwardData.SquareFeedMsg...,
			)
			forwardNotificationPubkeyMap[p] = nf
			log.Debugf("created notification for user %s", logmask.Pubkey(p))
		}
		log.Debugf("created %d post notifications", len(forwardNotificationPubkeyMap))
	}
	// Push the notification of a newly published interaction
	if interaction != nil {
		log.Debugf("building interaction notification for type=%s, eventID=%s, method=%s",
			interaction.Type, interaction.EventID, method)

		if post == nil {
			log.Errorf("missing root post info for interaction %s, cannot proceed", interaction.EventID)
			return
		}

		log.Debugf("checking users who interacted with rootPostID=%s", interaction.RootPostID)
		interactedList, err := s.checkUsersInteractedWithPost(ctx, onlinePubkeys, interaction.RootPostID)
		if err != nil {
			// Degraded: the self-involved flag of the pushed notifications may be missing
			log.Warnf("notification fan-out: checking earlier interactions failed, continuing: interaction=%s, method=%s: %v",
				interaction.EventID, method, err)
		}
		log.Debugf("found %d users who previously interacted with post", len(interactedList))

		interactedMap := make(map[string]struct{}, len(interactedList))
		for _, i := range interactedList {
			interactedMap[i] = struct{}{}
		}

		rootPost := s.buildNotificationRootPost(post)
		log.Debugf("built root post notification for eventID=%s", post.EventID)

		// Construct ForwardNotification
		notifyForward := &notification.ForwardNotification{
			Category: "moments",
			ForwardData: notification.ForwardData{
				SquareFeedMsg: make([]notification.ItemNotification, 0),
			},
		}

		var notifyLike *notification.LikeNotification
		var notifyReply *notification.ReplyNotification
		var isReLikeAfterCancel bool

		switch interaction.Type {
		case constant.InteractionTypeLike:
			log.Debugf("building like notification for eventID=%s", interaction.EventID)
			notifyLike = s.buildLikeNotification(interaction, method)
			notifyForward.ForwardData.SquareFeedMsg = append(notifyForward.ForwardData.SquareFeedMsg, notification.ItemNotification{
				Type:   "like",
				PostID: interaction.RootPostID,
				Like:   notifyLike,
				Post:   rootPost,
			})

			log.Debugf("checking if this is a re-like after cancel for user=%s, post=%s",
				logmask.Pubkey(interaction.AuthorPubkey), interaction.RootPostID)
			isReLikeAfterCancel, err = s.isReLikeAfterCancel(ctx, interaction.AuthorPubkey, interaction.RootPostID, interaction.InteractedAt)
			if err != nil {
				log.Warnf("notification fan-out: re-like check failed, treated as a first like: interaction=%s, author=%s, post=%s: %v",
					interaction.EventID, logmask.Pubkey(interaction.AuthorPubkey), interaction.RootPostID, err)
				isReLikeAfterCancel = false
			} else {
				log.Debugf("isReLikeAfterCancel=%t", isReLikeAfterCancel)
			}

		case constant.InteractionTypeReply:
			log.Debugf("building reply notification for eventID=%s", interaction.EventID)
			notifyReply = s.buildReplyNotification(interaction, method)
			notifyForward.ForwardData.SquareFeedMsg = append(notifyForward.ForwardData.SquareFeedMsg, notification.ItemNotification{
				Type:   "reply",
				PostID: interaction.RootPostID,
				Reply:  notifyReply,
				Post:   rootPost,
			})
		}

		if notifyLike == nil && notifyReply == nil {
			log.Warnf("notification skipped: unsupported interaction type %q: interaction=%s, method=%s",
				interaction.Type, interaction.EventID, method)
			return
		}

		if len(notifyForward.ForwardData.SquareFeedMsg) == 0 {
			// Not reachable after the check above
			log.Debugf("no valid notifications built for interaction %s, method=%s, exiting", interaction.EventID, method)
			return
		}

		// Construct forwardNotificationPubkeyMap for each user
		log.Debugf("creating individual notifications for %d online users", len(onlinePubkeys))
		for _, p := range onlinePubkeys {
			nf := new(notification.ForwardNotification)
			*nf = *notifyForward
			nf.TargetPubkeys = append([]string{}, p)
			nf.ForwardData.SquareFeedMsg = append(
				[]notification.ItemNotification(nil),
				notifyForward.ForwardData.SquareFeedMsg...,
			)

			// Whether this user has interacted with the original post
			var self bool
			_, self = interactedMap[p]
			log.Debugf("user %s self-involved=%t", logmask.Pubkey(p), self)

			for i := range nf.ForwardData.SquareFeedMsg {
				item := nf.ForwardData.SquareFeedMsg[i]
				if item.Like != nil {
					if isReLikeAfterCancel || item.Like.AuthorPubkey == p {
						self = false
					}
					likeCopy := *item.Like
					likeCopy.IsSelfInvolved = self
					item.Like = &likeCopy
				}
				if item.Reply != nil {
					if item.Reply.AuthorPubkey == p {
						self = false
					}
					replyCopy := *item.Reply
					replyCopy.IsSelfInvolved = self
					item.Reply = &replyCopy
				}
				nf.ForwardData.SquareFeedMsg[i] = item
			}
			forwardNotificationPubkeyMap[p] = nf
			log.Debugf("created notification for user %s", logmask.Pubkey(p))
		}
		log.Debugf("created %d interaction notifications", len(forwardNotificationPubkeyMap))
	}

	// Call forwardNotification to push in batch
	if len(forwardNotificationPubkeyMap) == 0 {
		log.Debugf("no notifications to forward")
		return
	}

	successCount, failureCount := s.forwardAll(ctx, forwardNotificationPubkeyMap, s.forwardNotification,
		method, fanOutEventID(interaction, post))

	notificationBuildDuration := time.Since(notificationBuildStartTime)
	totalDuration := time.Since(startTime)

	log.Infof("notification fan-out done: method=%s, event=%s, success=%d, failure=%d, total=%d, build_duration=%v, total_duration=%v",
		method, fanOutEventID(interaction, post), successCount, failureCount, len(forwardNotificationPubkeyMap),
		notificationBuildDuration, totalDuration)
}

// fanOutEventID returns the id of the event a notification fan-out is about: the interaction, or else the post.
func fanOutEventID(interaction *modelGorm.PostInteraction, post *modelGorm.Post) string {
	if interaction != nil {
		return interaction.EventID
	}
	if post != nil {
		return post.EventID
	}
	return ""
}

// forwardAll pushes every notification of targets concurrently (at most MaxForwardConcurrency at a time) with forward
// and returns the number of successful and failed pushes. The failures are logged once, as one line: ERROR when no
// push succeeded, WARN otherwise. A panicking push is recovered, logged with its stack and counted as a failure.
func (s *NotifyService) forwardAll(
	ctx *apicontext.ApiContext,
	targets map[string]*notification.ForwardNotification,
	forward func(*apicontext.ApiContext, *notification.ForwardNotification) error,
	method, eventID string,
) (successCount, failureCount int) {
	// Set the maximum concurrency limit
	semaphore := make(chan struct{}, s.Config.Basic.MaxForwardConcurrency)

	// Used to collect the push results
	type forwardResult struct {
		pubkey string
		err    error
	}

	resultChan := make(chan forwardResult, len(targets))
	bind := log.CaptureTrace()

	// Push notifications concurrently
	for pubkey, notificationMsg := range targets {
		go func(pk string, notif *notification.ForwardNotification) {
			defer bind()()
			// Acquire the semaphore to limit the concurrency
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			// Execute the push; a panic still delivers a result, so that the collector below is not left waiting
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						log.RecoveredPanic("notification forward", r)
						err = fmt.Errorf("push panicked: %v", r)
					}
				}()
				return forward(ctx, notif)
			}()
			resultChan <- forwardResult{
				pubkey: pk,
				err:    err,
			}
		}(pubkey, notificationMsg)
	}

	// Collect all push results
	var firstErr error
	var firstFailedPubkey string

	for i := 0; i < len(targets); i++ {
		result := <-resultChan
		if result.err != nil {
			failureCount++
			if firstErr == nil {
				firstErr, firstFailedPubkey = result.err, result.pubkey
			}
		} else {
			log.Debugf("forwarded notification to %s", logmask.Pubkey(result.pubkey))
			successCount++
		}
	}

	if failureCount > 0 {
		logFailures := log.Warnf
		if successCount == 0 {
			logFailures = log.Errorf
		}
		logFailures("notification push failed for %d of %d targets: method=%s, event=%s, first pubkey=%s: %v",
			failureCount, len(targets), method, eventID, logmask.Pubkey(firstFailedPubkey), firstErr)
	}

	return successCount, failureCount
}

func (s *NotifyService) buildLikeNotification(interaction *modelGorm.PostInteraction, method string) *notification.LikeNotification {
	var deletedAt *int64
	if method == constant.NotificationDelete {
		deletedAt = interaction.DeletedAt
	}

	return &notification.LikeNotification{
		LikeID:       interaction.EventID,
		AuthorPubkey: interaction.AuthorPubkey,
		PublishedAt:  interaction.InteractedAt,
		DeletedAt:    deletedAt,
	}
}

func (s *NotifyService) buildReplyNotification(interaction *modelGorm.PostInteraction, method string) *notification.ReplyNotification {
	content := ""
	if interaction.Content != nil {
		content = *interaction.Content
	}

	var deletedAt *int64
	if method == constant.NotificationDelete {
		deletedAt = interaction.DeletedAt
	}

	var replyToPubkey string
	if interaction.ParentEventID != nil && interaction.ParentPubkey != nil {
		replyToPubkey = *interaction.ParentPubkey
	}

	return &notification.ReplyNotification{
		ReplyID:       interaction.EventID,
		AuthorPubkey:  interaction.AuthorPubkey,
		Content:       content,
		ReplyToPubkey: replyToPubkey,
		MediaList:     s.convertMediaListToResponse(interaction.MediaList),
		PublishedAt:   interaction.InteractedAt,
		DeletedAt:     deletedAt,
	}
}

func (s *NotifyService) buildPostNotification(post *modelGorm.Post, method string) *notification.PostNotification {
	var deletedAt *int64
	if method == constant.NotificationDelete {
		deletedAt = post.DeletedAt
	}
	var articleInfo *modelGorm.ArticleInfo
	if post.ArticleInfo != nil {
		articleInfo = post.ArticleInfo
	}

	return &notification.PostNotification{
		PostID:       post.EventID,
		AuthorPubkey: post.AuthorPubkey,
		Content:      post.Content,
		MediaList:    s.convertMediaListToResponse(post.MediaList),
		ArticleInfo:  articleInfo,
		PublishedAt:  post.PublishedAt,
		DeletedAt:    deletedAt,
	}
}

func (s *NotifyService) buildNotificationRootPost(post *modelGorm.Post) *notification.PostNotification {
	var articleInfo *modelGorm.ArticleInfo
	if post.ArticleInfo != nil {
		articleInfo = post.ArticleInfo
	}
	rootPost := &notification.PostNotification{
		PostID:       post.EventID,
		AuthorPubkey: post.AuthorPubkey,
		Content:      post.Content,
		MediaList:    s.convertMediaListToResponse(post.MediaList),
		ArticleInfo:  articleInfo,
		PublishedAt:  post.PublishedAt,
	}
	if post.DeletedAt != nil {
		v := *post.DeletedAt
		rootPost.DeletedAt = &v
	}

	return rootPost
}

func (s *NotifyService) convertMediaListToResponse(mediaList modelGorm.MediaList) []notification.MediaItem {
	result := make([]notification.MediaItem, 0, len(mediaList))

	for _, media := range mediaList {
		item := notification.MediaItem{Type: media.Type}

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
			// Unsupported media type, skip
			continue
		}

		result = append(result, item)
	}

	return result
}

// Intersection: rootList ∩ authorList (when parentList is empty)
// or rootList ∩ authorList ∩ parentList (when parentList is not empty)
// All are de-duplicated by FriendPubkey (TargetPubkey) and returned
func (s *NotifyService) intersectByFriendPubkey(rootList, authorList, parentList []modelGorm.Relation) []string {
	// Make rootList a set
	rootSet := make(map[string]struct{}, len(rootList))
	for _, it := range rootList {
		if it.TargetPubkey != "" {
			rootSet[it.TargetPubkey] = struct{}{}
		}
	}

	// parent -> set (when parentList is not empty)
	useParent := len(parentList) > 0
	var parentSet map[string]struct{}
	if useParent {
		parentSet = make(map[string]struct{}, len(parentList))
		for _, it := range parentList {
			if pk := it.TargetPubkey; pk != "" {
				parentSet[pk] = struct{}{}
			}
		}
	}

	capHint := min(len(rootList), len(authorList))
	if useParent {
		capHint = min(capHint, len(parentList))
	}

	out := make([]string, 0, capHint)
	seen := make(map[string]struct{}, capHint)

	// Take the order of authorList as the baseline for the intersection filter and de-duplication
	for _, it := range authorList {
		k := it.TargetPubkey
		if k == "" {
			continue
		}
		if _, ok := rootSet[k]; !ok {
			continue
		}
		if useParent {
			if _, ok := parentSet[k]; !ok {
				continue
			}
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

// isReLikeAfterCancel decides whether a user's like on a post is a repeated like after a cancellation
// Returns true if this is a repeated like (the like was cancelled before)
func (s *NotifyService) isReLikeAfterCancel(ctx *apicontext.ApiContext, userPubkey, postID string, currentLikeTime int64) (bool, error) {
	ctx.Trace()

	if userPubkey == "" || postID == "" {
		return false, fmt.Errorf("userPubkey and postID cannot be empty")
	}

	// Use the new repo method to get all like interaction records of this user on this post (queries the last 5 years of data)
	userLikeInteractions, err := s.PostsRepo.GetUserLikeInteractionsForPost(ctx, userPubkey, postID, 5)
	if err != nil {
		return false, fmt.Errorf("failed to get user like interactions: %w", err)
	}

	// If there is no history, this is the first like
	if len(userLikeInteractions) == 0 {
		return false, nil
	}

	// Check whether a cancellation record exists before the current like time
	hasEarlierCancel := false
	for _, interaction := range userLikeInteractions {
		// Only look at records earlier than the current like time
		if interaction.InteractedAt >= currentLikeTime {
			continue
		}

		// If a deleted like record is found, the like was cancelled before
		if interaction.DeletedAt != nil {
			hasEarlierCancel = true
			break
		}
	}

	// If a cancellation record exists before the current like, it is judged to be a repeated like
	return hasEarlierCancel, nil
}

func (s *NotifyService) preferPost(a, b *modelGorm.Post) *modelGorm.Post {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	// Not deleted takes priority
	aDeleted := a.DeletedAt != nil
	bDeleted := b.DeletedAt != nil
	if aDeleted != bDeleted {
		if !aDeleted {
			return a
		}
		return b
	}
	// Both not deleted or both deleted: go by update time
	if a.UpdatedAt >= b.UpdatedAt {
		return a
	}
	return b
}

func (s *NotifyService) mergePostMaps(a, b map[string]*modelGorm.Post) map[string]*modelGorm.Post {
	merged := make(map[string]*modelGorm.Post, len(a)+len(b))

	// Copy a first
	for k, v := range a {
		if v == nil {
			continue
		}
		merged[k] = v
	}
	// Then merge b; on a conflict, choose the better one according to preferPost
	for k, v := range b {
		if v == nil {
			continue
		}
		if cur, ok := merged[k]; ok {
			merged[k] = s.preferPost(cur, v)
		} else {
			merged[k] = v
		}
	}
	return merged
}
