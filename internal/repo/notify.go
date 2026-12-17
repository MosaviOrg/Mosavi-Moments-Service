package repo

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/notification"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/go-redis/redis"
)

type NotifyRepo struct {
	redis          *infra.Redis
	client         *infra.MomentsClient
	entryPointRepo *EntryPointRepo
	relationsRepo  *RelationsRepo
	postsRepo      *PostsRepo
	tableRouter    *infra.TableRouter
}

func NewNotifyRepo(
	redis *infra.Redis,
	client *infra.MomentsClient,
	entryPointRepo *EntryPointRepo,
	relationsRepo *RelationsRepo,
	postsRepo *PostsRepo) *NotifyRepo {
	return &NotifyRepo{
		redis:          redis,
		client:         client,
		entryPointRepo: entryPointRepo,
		relationsRepo:  relationsRepo,
		postsRepo:      postsRepo,
		tableRouter:    client.TableRouter,
	}
}

// getOnlineTriggerKey generates the Redis key of the online trigger
func (r *NotifyRepo) getOnlineTriggerKey(ctx *apicontext.ApiContext, pubkey string) string {
	ctx.Trace()
	return fmt.Sprintf("notify:online_trigger:%s", pubkey)
}

// IsRecentTrigger checks whether this is a duplicate trigger within the last 30 seconds
func (r *NotifyRepo) IsRecentTrigger(ctx *apicontext.ApiContext, pubkey string) (bool, error) {
	ctx.Trace()
	key := r.getOnlineTriggerKey(ctx, pubkey)

	// Use the Redis GET command to get the last trigger time
	result, err := r.redis.Client.Get(key).Result()
	if err != nil {
		// If the key does not exist, it is not a duplicate request
		if errors.Is(err, redis.Nil) {
			log.Debugf("no recent trigger found for %s", logmask.Pubkey(pubkey))
			return false, nil
		}
		// For other errors, return the error
		return false, fmt.Errorf("failed to get last trigger time from Redis: %w", err)
	}

	// Parse the timestamp
	lastTrigger, err := strconv.ParseInt(result, 10, 64)
	if err != nil {
		log.Warnf("failed to parse timestamp for %s: %v", logmask.Pubkey(pubkey), err)
		return false, fmt.Errorf("failed to parse timestamp: %w", err)
	}

	now := time.Now().UnixMilli()
	// If the last trigger was within 8 seconds, it is a duplicate request
	isRecent := now-lastTrigger < 8*1000

	if isRecent {
		log.Debugf("recent trigger detected for %s, last trigger: %d ms ago",
			logmask.Pubkey(pubkey), now-lastTrigger)
	}

	return isRecent, nil
}

// RecordTrigger records the trigger time in Redis
func (r *NotifyRepo) RecordTrigger(ctx *apicontext.ApiContext, pubkey string) error {
	ctx.Trace()
	key := r.getOnlineTriggerKey(ctx, pubkey)
	now := time.Now().UnixMilli()

	// Use the Redis SET command to set the key and value with a 3-day expiry
	err := r.redis.Client.Set(key, now, 3*24*time.Hour).Err()
	if err != nil {
		return fmt.Errorf("failed to record trigger time to Redis: %w", err)
	}

	log.Debugf("recorded trigger time for %s at %d", logmask.Pubkey(pubkey), now)
	return nil
}

// GetTriggerPoint returns the entry point information of a user
func (r *NotifyRepo) GetTriggerPoint(ctx *apicontext.ApiContext, userPubkey string) (int64, error) {
	ctx.Trace()

	key := r.getOnlineTriggerKey(ctx, userPubkey)
	defaultTime := time.Now().AddDate(0, 0, -3).UnixMilli()

	// Use the Redis GET command to get the last trigger time
	result, err := r.redis.Client.Get(key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			log.Debugf("no recent trigger found for %s", logmask.Pubkey(userPubkey))
			return defaultTime, nil
		}
		// For other errors, return the error
		return 0, fmt.Errorf("failed to get last trigger time from Redis: %w", err)
	}

	// Parse the timestamp
	lastTrigger, err := strconv.ParseInt(result, 10, 64)
	if err != nil {
		log.Warnf("failed to parse timestamp for %s: %v", logmask.Pubkey(userPubkey), err)
		return 0, fmt.Errorf("failed to parse timestamp: %w", err)
	}

	return lastTrigger, nil
}

// GetUnreadNotifications returns the unread notifications of a user
func (r *NotifyRepo) GetUnreadNotifications(ctx *apicontext.ApiContext, pubkey string) ([]notification.ItemNotification, error) {
	ctx.Trace()

	// Get the time point at which the user last entered Moments
	lastEnterTime, err := r.GetFirstEnterTime(ctx, pubkey)
	if err != nil {
		return nil, fmt.Errorf("failed to get last enter time: %w", err)
	}
	lastFetchPostTime, err := r.GetLastFetchPostTime(ctx, pubkey)
	if err != nil {
		return nil, fmt.Errorf("failed to get last enter time: %w", err)
	}

	log.Debugf("checking notifications since last enter time %d for %s",
		lastEnterTime, logmask.Pubkey(pubkey))

	var allNotifications []notification.ItemNotification

	// Fetch the notification kinds concurrently
	type notificationResult struct {
		notifications []notification.ItemNotification
		err           error
		notifType     string
	}

	results := make(chan notificationResult, 3)

	// The lines written by the queries carry the caller's trace id
	bind := log.CaptureTrace()

	// 1. Get like notifications
	go func() {
		defer bind()()
		notifications, err := r.getLikeNotifications(ctx, pubkey, lastEnterTime)
		results <- notificationResult{notifications, err, "like"}
	}()

	// 2. Get comment notifications
	go func() {
		defer bind()()
		notifications, err := r.getReplyNotifications(ctx, pubkey, lastEnterTime)
		results <- notificationResult{notifications, err, "reply"}
	}()

	// 3. Get friend post notifications
	go func() {
		defer bind()()
		notifications, err := r.getFriendPostNotifications(ctx, pubkey, lastFetchPostTime)
		results <- notificationResult{notifications, err, "post"}
	}()

	// Collect the results
	for i := 0; i < 3; i++ {
		result := <-results
		if result.err != nil {
			log.Warnf("failed to get %s notifications for %s: %v",
				result.notifType, logmask.Pubkey(pubkey), result.err)
		} else {
			allNotifications = append(allNotifications, result.notifications...)
		}
	}

	log.Debugf("found %d total notifications for %s", len(allNotifications), logmask.Pubkey(pubkey))
	return allNotifications, nil
}

// GetFirstEnterTime returns the time at which a user last entered Moments
func (r *NotifyRepo) GetFirstEnterTime(ctx *apicontext.ApiContext, pubkey string) (int64, error) {
	ctx.Trace()

	_, lastEnterTime, err1 := r.entryPointRepo.GetEnterPoint(ctx, pubkey)
	_, lastQueryTime, err2 := r.entryPointRepo.GetQueryNotifyPoint(ctx, pubkey)
	lastTriggerTime, err3 := r.GetTriggerPoint(ctx, pubkey)
	// If all three fail, fall back to 3 days ago
	if err1 != nil && err2 != nil && err3 != nil {
		log.Warnf("failed to get the enter, query-notify and trigger time of user %s, falling back to 3 days ago: enter: %v; query-notify: %v; trigger: %v",
			logmask.Pubkey(pubkey), err1, err2, err3)
		return time.Now().AddDate(0, 0, -3).UnixMilli(), nil
	}
	if err1 != nil || err2 != nil || err3 != nil {
		// The errors are handled here (the time points that could be read are used): log them once
		log.Warnf("failed to get some time points of user %s, using the others: enter: %v; query-notify: %v; trigger: %v",
			logmask.Pubkey(pubkey), err1, err2, err3)
	}
	// Take the newer of the two timestamps (a value of 0 is treated as invalid)
	var times []int64
	if lastEnterTime > 0 {
		times = append(times, lastEnterTime)
	}
	if lastQueryTime > 0 {
		times = append(times, lastQueryTime)
	}
	if lastTriggerTime > 0 {
		times = append(times, lastTriggerTime)
	}
	if len(times) == 0 {
		// If both are 0, there is no record; return the default value
		return time.Now().AddDate(0, 0, -3).UnixMilli(), nil
	}
	// Take the maximum
	first := times[0]
	for _, t := range times[1:] {
		if t < first {
			first = t
		}
	}
	return first, nil
}

// GetLastFetchPostTime returns the time at which a user last entered Moments
func (r *NotifyRepo) GetLastFetchPostTime(ctx *apicontext.ApiContext, pubkey string) (int64, error) {
	ctx.Trace()

	now := time.Now()
	oneMonthAgo := now.AddDate(0, -1, 0).UnixMilli()

	_, lastEnterTime, err := r.entryPointRepo.GetEnterPoint(ctx, pubkey)
	if err != nil {
		log.Warnf("failed to get the enter time of user %s, falling back to one month ago: %v", logmask.Pubkey(pubkey), err)
		return oneMonthAgo, nil
	}

	if lastEnterTime <= 0 || lastEnterTime < oneMonthAgo {
		return oneMonthAgo, nil
	}

	if lastEnterTime > now.UnixMilli() {
		return now.UnixMilli(), nil
	}

	return lastEnterTime, nil
}

// getLikeNotifications finds likes with deleted_at > since or interacted_at > since.
// It then groups by (author_pubkey, root_post_id), keeps the earliest and the latest record (possibly the same one), and returns them sorted by interacted_at ASC.
func (r *NotifyRepo) getLikeNotifications(ctx *apicontext.ApiContext, userPubkey string, since int64) ([]notification.ItemNotification, error) {
	ctx.Trace()

	now := time.Now().UnixMilli()
	interactionTables := r.getTablesForTimeRange("post_interactions", since, now)

	// Merge the earliest record: key = author|root
	type row struct {
		EventID      string `gorm:"column:event_id"`
		AuthorPubkey string `gorm:"column:author_pubkey"`
		InteractedAt int64  `gorm:"column:interacted_at"`
		DeletedAt    *int64 `gorm:"column:deleted_at"`
		RootPostID   string `gorm:"column:root_post_id"`
	}
	type pair struct {
		min *row // earliest interacted_at
		max *row // latest interacted_at
	}

	keyOf := func(author, root string) string { return author + "|" + root }
	agg := make(map[string]pair)

	// Merger: maintains the earliest / latest of each group by interacted_at
	absorb := func(r0 row) {
		k := keyOf(r0.AuthorPubkey, r0.RootPostID)
		p := agg[k]
		if p.min == nil || r0.InteractedAt < p.min.InteractedAt {
			tmp := r0
			p.min = &tmp
		}
		if p.max == nil || r0.InteractedAt > p.max.InteractedAt {
			tmp := r0
			p.max = &tmp
		}
		agg[k] = p
	}

	var likeFailures tableFailures
	for _, tbl := range interactionTables {
		if !r.tableRouter.TableExistsInDB(tbl) {
			log.Debugf("skipping non-existent table %s", tbl)
			continue
		}

		var rows []row
		if err := r.client.DB.WithContext(ctx.Context).
			Table(tbl).
			Select("event_id, author_pubkey, interacted_at, deleted_at, root_post_id, updated_at").
			Where("root_pubkey = ? AND type = ? AND updated_at > ?",
				userPubkey, constants.InteractionTypeLike, since).
			Order("interacted_at ASC").
			Scan(&rows).Error; err != nil {
			likeFailures.add(tbl, err)
			continue
		}

		for _, r0 := range rows {
			absorb(r0)
		}
	}
	likeFailures.log(len(interactionTables), "like notifications of user %s (answered without the failed tables)", logmask.Pubkey(userPubkey))
	// Assemble the output: append the earliest and the latest of each group (only once if they are the same)
	toLikeItem := func(e row, isSelfInvolved bool) notification.ItemNotification {
		return notification.ItemNotification{
			Type:   "like",
			PostID: e.RootPostID,
			Like: &notification.LikeNotification{
				LikeID:         e.EventID,
				AuthorPubkey:   e.AuthorPubkey,
				PublishedAt:    e.InteractedAt,
				IsSelfInvolved: isSelfInvolved,
			},
		}
	}
	toCancelLikeItem := func(e row) notification.ItemNotification {
		return notification.ItemNotification{
			Type:   "like",
			PostID: e.RootPostID,
			Like: &notification.LikeNotification{
				LikeID:         e.EventID,
				AuthorPubkey:   e.AuthorPubkey,
				PublishedAt:    e.InteractedAt,
				DeletedAt:      e.DeletedAt,
				IsSelfInvolved: true,
			},
		}
	}

	// Build the notification. A failed like-history lookup marks the item as not self-involved: one line per call.
	out := make([]notification.ItemNotification, 0, len(agg)*2)
	historyFailed := 0
	var firstHistoryErr error
	for _, e := range agg {
		if e.min == nil {
			continue
		}
		isSelfInvolved := true
		userLikeInteractions, err := r.postsRepo.GetUserLikeInteractionsForPost(ctx, userPubkey, e.min.RootPostID, 5)
		if e.min != nil {
			if err != nil {
				isSelfInvolved = false
				historyFailed++
				if firstHistoryErr == nil {
					firstHistoryErr = err
				}
			}
			log.Debugf(
				"check prior cancels -> user=%s root_post_id=%s min_interacted_at=%d candidates=%d",
				logmask.Pubkey(userPubkey), e.min.RootPostID, e.min.InteractedAt, len(userLikeInteractions),
			)
			for _, interaction := range userLikeInteractions {
				// Check whether there is a record later than the time of the first like
				if interaction.InteractedAt > e.min.InteractedAt {
					log.Debugf(
						"prior cancel detected -> user=%s root_post_id=%s history_interacted_at=%d history_deleted_at=%v min_interacted_at=%d",
						logmask.Pubkey(userPubkey), e.min.RootPostID, interaction.InteractedAt, interaction.DeletedAt, e.min.InteractedAt,
					)
					isSelfInvolved = false
					break
				}
			}
			out = append(out, toLikeItem(*e.min, isSelfInvolved))
		}
		if e.max != nil && e.max.DeletedAt != nil {
			out = append(out, toCancelLikeItem(*e.max))
		}
	}
	if historyFailed > 0 {
		log.Warnf("like notifications of user %s: like history lookup failed for %d of %d posts (marked as not self-involved), first error: %v",
			logmask.Pubkey(userPubkey), historyFailed, len(agg), firstHistoryErr)
	}
	log.Debugf(
		"assembled %d item(s) from %d group(s) for user=%s (since=%d)",
		len(out), len(agg), logmask.Pubkey(userPubkey), since,
	)
	// Sort + limit the count
	return r.sortAndLimitNotifications(out, 100), nil
}

// getReplyNotifications gets comment notifications (cross-shard query)
func (r *NotifyRepo) getReplyNotifications(ctx *apicontext.ApiContext, userPubkey string, since int64) ([]notification.ItemNotification, error) {
	ctx.Trace()

	now := time.Now().UnixMilli()

	// Get the table names to query (at most 2 tables)
	interactionTables := r.getTablesForTimeRange("post_interactions", since, now)

	var allNotifications []notification.ItemNotification

	// Iterate over each interaction table
	var replyFailures tableFailures
	defer func() {
		replyFailures.log(len(interactionTables), "reply notifications of user %s (answered without the failed tables)", logmask.Pubkey(userPubkey))
	}()
	for _, interactionTable := range interactionTables {
		// Check whether the table exists
		if !r.tableRouter.TableExistsInDB(interactionTable) {
			log.Debugf("skipping non-existent table %s", interactionTable)
			continue
		}

		var interactions []struct {
			EventID       string              `gorm:"column:event_id" json:"event_id"`
			AuthorPubkey  string              `gorm:"column:author_pubkey" json:"author_pubkey"`
			InteractedAt  int64               `gorm:"column:interacted_at" json:"interacted_at"`
			DeletedAt     *int64              `gorm:"column:deleted_at" json:"deleted_at"`
			Content       *string             `gorm:"column:content" json:"content"`
			MediaList     modelGorm.MediaList `gorm:"column:media_list" json:"media_list"`
			RootPostID    string              `gorm:"column:root_post_id" json:"root_post_id"`
			ParentEventID *string             `gorm:"column:parent_event_id" json:"parent_event_id"`
			ParentPubkey  *string             `gorm:"column:parent_pubkey" json:"parent_pubkey"`
		}

		// Query the post_interactions table directly for comments on the user's posts or replies to the user's comments
		query := r.client.DB.WithContext(ctx.Context).
			Table(interactionTable).
			Select("event_id, author_pubkey, interacted_at, deleted_at, content, media_list, root_post_id, parent_event_id, parent_pubkey").
			Where("(root_pubkey = ? OR parent_pubkey = ?) AND type = ? AND interacted_at > ? AND deleted_at IS NULL",
				userPubkey, userPubkey, constants.InteractionTypeComment, since).
			Order("interacted_at DESC").
			Limit(100)

		if err := query.Scan(&interactions).Error; err != nil {
			replyFailures.add(interactionTable, err)
			continue
		}

		// Convert to the notification format
		for _, interaction := range interactions {
			content := ""
			if interaction.Content != nil {
				content = *interaction.Content
			}

			// Convert MediaList
			var mediaList []notification.MediaItem
			mediaList = r.convertMediaListToResponse(interaction.MediaList)

			// Get the pubkey of the user replied to (if it is a reply to a comment)
			replyToPubkey := ""
			if interaction.ParentEventID != nil && interaction.ParentPubkey != nil {
				replyToPubkey = *interaction.ParentPubkey
			}

			notifyReply := notification.ItemNotification{
				Type:   "reply",
				PostID: interaction.RootPostID,
				Reply: &notification.ReplyNotification{
					ReplyID:        interaction.EventID,
					AuthorPubkey:   interaction.AuthorPubkey,
					Content:        content,
					ReplyToPubkey:  replyToPubkey,
					MediaList:      mediaList,
					IsSelfInvolved: true,
					PublishedAt:    interaction.InteractedAt,
				},
			}
			allNotifications = append(allNotifications, notifyReply)
			if interaction.DeletedAt != nil {
				notifyReplyDelete := notification.ItemNotification{
					Type:   "reply",
					PostID: interaction.RootPostID,
					Reply: &notification.ReplyNotification{
						ReplyID:        interaction.EventID,
						AuthorPubkey:   interaction.AuthorPubkey,
						Content:        content,
						ReplyToPubkey:  replyToPubkey,
						MediaList:      mediaList,
						IsSelfInvolved: true,
						PublishedAt:    interaction.InteractedAt,
						DeletedAt:      interaction.DeletedAt,
					},
				}
				allNotifications = append(allNotifications, notifyReplyDelete)
			}
		}
	}

	// Sort by time and limit the count
	return r.sortAndLimitNotifications(allNotifications, 100), nil
}

// getFriendPostNotifications gets the notifications of posts published by friends
func (r *NotifyRepo) getFriendPostNotifications(ctx *apicontext.ApiContext, userPubkey string, since int64) ([]notification.ItemNotification, error) {
	ctx.Trace()

	// 1. Get the user's friend list first
	friends, count, err := r.relationsRepo.GetFriendsList(ctx, userPubkey, 0, 0) // get all friends
	if err != nil {
		return nil, fmt.Errorf("failed to get friends list: %w", err)
	}

	if count == 0 {
		return []notification.ItemNotification{}, nil
	}

	// 2. Extract the friends' pubkey list
	friendPubkeys := make([]string, 0, len(friends))
	for _, friend := range friends {
		friendPubkeys = append(friendPubkeys, friend.TargetPubkey)
	}

	// 3. Get the table names to query (at most 2 tables)
	now := time.Now().UnixMilli()
	postsTables := r.getTablesForTimeRange("posts", since, now)

	var allNotifications []notification.ItemNotification

	// Iterate over each posts table
	var postFailures tableFailures
	defer func() {
		postFailures.log(len(postsTables), "friend post notifications of user %s (answered without the failed tables)", logmask.Pubkey(userPubkey))
	}()
	for _, postsTable := range postsTables {
		// Check whether the table exists
		if !r.tableRouter.TableExistsInDB(postsTable) {
			log.Debugf("skipping non-existent table %s", postsTable)
			continue
		}

		var posts []struct {
			EventID      string              `gorm:"column:event_id" json:"event_id"`
			AuthorPubkey string              `gorm:"column:author_pubkey" json:"author_pubkey"`
			Content      *string             `gorm:"column:content" json:"content"`
			PublishedAt  int64               `gorm:"column:published_at" json:"published_at"`
			DeletedAt    *int64              `gorm:"column:deleted_at" json:"deleted_at"`
			MediaList    modelGorm.MediaList `gorm:"column:media_list" json:"media_list"`
		}

		// Query the posts table directly
		query := r.client.DB.WithContext(ctx.Context).
			Table(postsTable).
			Select("event_id, author_pubkey, content, published_at, deleted_at, media_list").
			Where("author_pubkey IN ? AND published_at > ?", friendPubkeys, since).
			Order("published_at DESC").
			Limit(100)

		if err := query.Scan(&posts).Error; err != nil {
			postFailures.add(postsTable, err)
			continue
		}

		// Convert to the notification format
		for _, post := range posts {
			content := ""
			if post.Content != nil {
				content = *post.Content
			}
			// Convert MediaList
			var mediaList []notification.MediaItem
			mediaList = r.convertMediaListToResponse(post.MediaList)

			// Create the post notification
			notifyPost := notification.ItemNotification{
				Type:   "post",
				PostID: post.EventID,
				Post: &notification.PostNotification{
					PostID:       post.EventID,
					AuthorPubkey: post.AuthorPubkey,
					Content:      content,
					MediaList:    mediaList,
					PublishedAt:  post.PublishedAt,
				},
			}
			allNotifications = append(allNotifications, notifyPost)
			if post.DeletedAt != nil {
				notifyPostDelete := notification.ItemNotification{
					Type:   "post",
					PostID: post.EventID,
					Post: &notification.PostNotification{
						PostID:       post.EventID,
						AuthorPubkey: post.AuthorPubkey,
						Content:      content,
						MediaList:    mediaList,
						PublishedAt:  post.PublishedAt,
						DeletedAt:    post.DeletedAt,
					},
				}
				allNotifications = append(allNotifications, notifyPostDelete)
			}
		}
	}

	// Sort by time and limit the count
	return r.sortAndLimitNotifications(allNotifications, 100), nil
}

// sortAndLimitNotifications sorts notifications by time and limits the count
func (r *NotifyRepo) sortAndLimitNotifications(notifications []notification.ItemNotification, limit int) []notification.ItemNotification {
	if len(notifications) == 0 {
		return notifications
	}

	// Use a simple bubble sort, in descending order of publishedAt
	sorted := make([]notification.ItemNotification, len(notifications))
	copy(sorted, notifications)

	for i := 0; i < len(sorted); i++ {
		for j := 0; j < len(sorted)-1-i; j++ {
			time1 := r.getNotificationTime(sorted[j])
			time2 := r.getNotificationTime(sorted[j+1])
			if time1 < time2 {
				sorted[j], sorted[j+1] = sorted[j+1], sorted[j]
			}
		}
	}

	// Limit the count
	if len(sorted) > limit {
		sorted = sorted[:limit]
	}

	return sorted
}

// getNotificationTime gets the notification time
func (r *NotifyRepo) getNotificationTime(notif notification.ItemNotification) int64 {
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

// getTablesForTimeRange gets the table names to query for a time range (at most 2 tables)
func (r *NotifyRepo) getTablesForTimeRange(baseTable string, startTime, endTime int64) []string {
	var tables []string

	// Get the table name of the start time
	startTableName := r.getTableNameByTime(baseTable, startTime)
	tables = append(tables, startTableName)

	// Get the table name of the end time
	endTableName := r.getTableNameByTime(baseTable, endTime)

	// If it is a different table, add the table of the end time
	if endTableName != startTableName {
		tables = append(tables, endTableName)
	}

	return tables
}

// getTableNameByTime gets the half-year table name from a timestamp, with this logic:
// August to January of the next year -> _YYYY08
// February to July -> _YYYY02
func (r *NotifyRepo) getTableNameByTime(baseTable string, timestamp int64) string {
	t := time.Unix(0, timestamp*int64(time.Millisecond))
	year := t.Year()
	month := int(t.Month())

	var tableYear int
	var tableSuffix string

	if month >= 8 || month == 1 {
		// Belongs to August to January of the next year; the table is "08", assigned to the current year
		if month == 1 {
			tableYear = year - 1 // January of the next year -> previous year
		} else {
			tableYear = year
		}
		tableSuffix = "08"
	} else {
		// Belongs to February to July; the table is "02"
		tableYear = year
		tableSuffix = "02"
	}

	return fmt.Sprintf("%s_%d%s", baseTable, tableYear, tableSuffix)
}

// IsOnline decides whether a user is online: the online time is within 24 hours and not overridden by a later offline
func (r *NotifyRepo) IsOnline(ctx *apicontext.ApiContext, pubkey string) (bool, error) {
	ctx.Trace()
	key := fmt.Sprintf("user:login_status:%s", pubkey)

	fields, err := r.redis.Client.HMGet(key, "online", "offline").Result()
	if err != nil {
		return false, fmt.Errorf("failed to get user status for %s: %w", logmask.Pubkey(pubkey), err)
	}

	now := time.Now().UnixMilli()

	var online, offline int64
	if s, ok := fields[0].(string); ok {
		online, _ = strconv.ParseInt(s, 10, 64)
	}
	if s, ok := fields[1].(string); ok {
		offline, _ = strconv.ParseInt(s, 10, 64)
	}

	if online == 0 {
		return false, nil
	}

	// If the online time has expired (valid within 24 hours)
	if now-online > 24*60*60*1000 {
		return false, nil
	}

	// If there is a later offline time that is after the online time, the user is not online
	if offline > online {
		return false, nil
	}

	return true, nil
}

func (r *NotifyRepo) convertMediaListToResponse(mediaList modelGorm.MediaList) []notification.MediaItem {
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
