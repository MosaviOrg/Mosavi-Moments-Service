package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

type PostsRepo struct {
	db          *gorm.DB
	tableRouter *infra.TableRouter
	queryLimits constant.QueryLimits
}

func NewPostsRepo(client *infra.MomentsClient) *PostsRepo {
	return &PostsRepo{
		db:          client.DB,
		tableRouter: client.TableRouter,
		queryLimits: constant.GetQueryLimits(),
	}
}

// publicPostVisibility is the only stored per-post visibility: public, no pubkey lists (per-post visibility is not
// supported, see req.PostEventSubmit.ValidateVisibility).
func publicPostVisibility() modelGorm.PostVisibility {
	return modelGorm.PostVisibility{
		Scope:          constants.DefaultVisibilityScope,
		IncludePubkeys: []string{},
		ExcludePubkeys: []string{},
	}
}

// CreatePost creates a post (transactional)
func (r *PostsRepo) CreatePost(ctx context.Context, request *req.PostEventSubmit) (*modelGorm.Post, error) {
	// Current timestamp (13-digit milliseconds)
	nowMs := time.Now().UnixMilli()

	// **Important: the actual publish time of the post decides which shard table it is stored in**
	publishTime := request.Event.CreatedAt * constants.SecondsToMilliseconds // convert to milliseconds

	log.Debugf("create post %s: created_at=%d, publish_time_ms=%d, server_now_ms=%d",
		request.Event.ID, request.Event.CreatedAt, publishTime, nowMs)

	// Make sure the sharded table exists (using the post publish time).
	// Errors are returned to the caller, which logs them where it handles them.
	if err := r.tableRouter.EnsureTableExists("events", publishTime); err != nil {
		log.Debugf("create post %s: ensure events table failed: %v", request.Event.ID, err)
		return nil, err
	}
	if err := r.tableRouter.EnsureTableExists("posts", publishTime); err != nil {
		log.Debugf("create post %s: ensure posts table failed: %v", request.Event.ID, err)
		return nil, err
	}

	// Get the dynamic table name (using the post publish time)
	eventsTable := r.tableRouter.GetTableName("events", publishTime)
	postsTable := r.tableRouter.GetTableName("posts", publishTime)

	log.Debugf("create post %s: events table %s, posts table %s", request.Event.ID, eventsTable, postsTable)

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Parse the post content
		var postContent req.PostContent
		if request.Event.Content != "" {
			if err := json.Unmarshal([]byte(request.Event.Content), &postContent); err != nil {
				log.Debugf("create post %s: parse content failed: %v", request.Event.ID, err)
				return err
			}
		}

		// 2. Save the Event to the sharded table
		event := &modelGorm.Event{
			EventID:     request.Event.ID,
			Kind:        request.Event.Kind,
			Pubkey:      request.Event.Pubkey,
			CreatedAt:   request.Event.CreatedAt, // store the client's created_at as is
			Content:     request.Event.Content,
			Signature:   request.Event.Sig,
			Tags:        convertTagsToStringArray(request.Event.Tags),
			PublishedAt: nowMs, // use the current server time (milliseconds)
			UpdatedAt:   nowMs, // server processing time
		}
		event.SetTableName(eventsTable)

		if err := tx.Model(event).Table(eventsTable).Create(event).Error; err != nil {
			log.Debugf("create post %s: insert into %s failed: %v", request.Event.ID, eventsTable, err)
			return err
		}

		// 3. Convert the media list format directly - keep the original structure
		var mediaList modelGorm.MediaList
		for _, media := range postContent.MediaList {
			// Store the original content and the parsed URL
			mediaItem := modelGorm.MediaItem{
				Type: media.Type, // use the numeric type directly, no conversion needed
			}

			// Try to extract the complete information from the original content
			var contentObj struct {
				URL       string `json:"url"`
				Width     *int64 `json:"width,omitempty"`
				Height    *int64 `json:"height,omitempty"`
				Duration  *int64 `json:"duration,omitempty"`
				Cover     string `json:"cover,omitempty"`
				Thumbnail string `json:"thumbnail,omitempty"`
				Size      *int64 `json:"size,omitempty"`
			}
			if err := json.Unmarshal([]byte(media.Content.String()), &contentObj); err == nil {
				// Content is a JSON object; extract all available properties
				mediaItem.URL = contentObj.URL
				mediaItem.Width = contentObj.Width
				mediaItem.Height = contentObj.Height
				// Convert the duration from seconds to milliseconds
				if contentObj.Duration != nil {
					durationMs := *contentObj.Duration * constants.SecondsToMilliseconds
					mediaItem.Duration = &durationMs
				}

				// If there is a non-empty cover field, set it as the cover URL
				if contentObj.Cover != "" {
					mediaItem.Cover = contentObj.Cover
				}
				if contentObj.Thumbnail != "" {
					mediaItem.Thumbnail = contentObj.Thumbnail
				}
			} else {
				// Content is a simple URL string
				mediaItem.URL = media.Content.String()
			}

			mediaList = append(mediaList, mediaItem)
		}

		// 4. Visibility: per-post visibility is not supported, every post is stored as public
		if err := request.ValidateVisibility(); err != nil {
			return err
		}
		visibility := publicPostVisibility()

		// 5. Build the article information (set only when there is content)
		var articleInfoPtr *modelGorm.ArticleInfo

		// If the request provides article information, parse it and use the requested value
		if len(postContent.ArticleInfo) > 0 {
			var articleInfo modelGorm.ArticleInfo
			if err := json.Unmarshal(postContent.ArticleInfo, &articleInfo); err != nil {
				return fmt.Errorf("failed to parse article info: %v", err)
			}
			// The client needs all fields to render: store it only when complete;
			// all empty is treated as not provided and stored as null; incomplete data is already rejected by the request validation layer, and this is a fallback rejection
			switch {
			case articleInfo.IsComplete():
				articleInfoPtr = &articleInfo
				log.Debugf("create post %s: articleInfo complete, stored", request.Event.ID)
			case articleInfo.IsEmpty():
				log.Debugf("create post %s: articleInfo empty, stored as null", request.Event.ID)
			default:
				return fmt.Errorf("incomplete articleInfo, all fields are required")
			}
		}

		// 6. Save the Post main table to the sharded table (all information combined)
		post := &modelGorm.Post{
			EventID:       request.Event.ID,
			AuthorPubkey:  request.Event.Pubkey,
			Content:       postContent.Content,
			ArticleInfo:   articleInfoPtr, // nil when there is no content, stored as null in the database
			MediaList:     mediaList,
			RemindPubkeys: request.RemindPubkeys, // may be empty; GORM handles it as an empty array
			Visibility:    visibility,
			PublishedAt:   nowMs, // use the current server time (milliseconds)
			UpdatedAt:     nowMs, // server processing time
		}

		post.SetTableName(postsTable)

		if err := tx.Model(post).Table(postsTable).Create(post).Error; err != nil {
			log.Debugf("create post %s: insert into %s failed: %v", request.Event.ID, postsTable, err)
			return err
		}

		// 6. The transaction is complete; returning nil means success
		return nil
	})

	if err != nil {
		return nil, err
	}

	// After the transaction succeeds, query the data again to make sure the field values are correct
	var finalPost modelGorm.Post
	finalPost.SetTableName(postsTable)
	err = r.db.WithContext(ctx).Table(postsTable).Where("event_id = ?", request.Event.ID).First(&finalPost).Error
	if err != nil {
		log.Debugf("create post %s: reload from %s failed: %v", request.Event.ID, postsTable, err)
		return nil, err
	}

	return &finalPost, nil
}

// GetPostByID gets the post detail by ID (supports cross-shard-table queries)
func (r *PostsRepo) GetPostByID(ctx context.Context, postID string) (*modelGorm.Post, error) {
	// Use the cross-shard query framework to search a wider range of shard tables (the last 3 years)
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli() // widen the search range to 3 years

	// Configure the cross-shard query - query from the newest table to the oldest
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "posts",
		TimeColumn:  "published_at",
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
		Direction:   "desc",                          // query from newest to oldest; new posts are more likely to be queried
		MaxTables:   r.queryLimits.MaxTablesForPosts, // use the configured maximum number of tables
		OrderByTime: false,                           // no sorting needed; return as soon as it is found
	}

	// Use the cross-shard query framework
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var post modelGorm.Post
		err := db.Table(tableName).
			Where("event_id = ? AND deleted_at IS NULL", postID).
			First(&post).Error

		if err == nil {
			log.Debugf("found post %s in table %s", postID, tableName)
			return &post, nil
		}

		// Errors other than "record not found" are logged once per query by CrossShardQuery
		return nil, err
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for post %s failed: %v", postID, err)
		return nil, err
	}

	// Find the first successful result
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if post, ok := result.Records.(*modelGorm.Post); ok {
				return post, nil
			}
		}
	}

	// Not found in any table
	log.Debugf("post %s not found in any table", postID)
	return nil, gorm.ErrRecordNotFound
}

// GetPostByIDIncludeDeleted queries post information by EventID (including deleted posts)
func (r *PostsRepo) GetPostByIDIncludeDeleted(ctx context.Context, postID string) (*modelGorm.Post, error) {
	log.Debugf("get post including deleted: post_id=%s", postID)

	// Use the cross-shard query framework to search the shard tables of the last year
	now := time.Now().UnixMilli()
	oneYearAgo := time.Now().AddDate(-5, 0, 0).UnixMilli()

	// Configure the cross-shard query
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "posts",
		TimeColumn:  "published_at", // shard by publish time
		StartTime:   &oneYearAgo,
		EndTime:     &now,
		Direction:   "desc",                          // query from newest to oldest; new posts are more likely to be queried
		MaxTables:   r.queryLimits.MaxTablesForPosts, // use the configured maximum number of tables
		OrderByTime: false,                           // no sorting needed; return as soon as it is found
	}

	// Use the cross-shard query framework
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var post modelGorm.Post
		// Note: deleted_at is not filtered here, so deleted posts are included
		err := db.Table(tableName).
			Where("event_id = ?", postID).
			First(&post).Error

		if err == nil {
			log.Debugf("found post %s in table %s", postID, tableName)
			return &post, nil
		}

		// Errors other than "record not found" are logged once per query by CrossShardQuery
		return nil, err
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for post %s failed: %v", postID, err)
		return nil, err
	}

	// Find the first successful result
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if post, ok := result.Records.(*modelGorm.Post); ok {
				return post, nil
			}
		}
	}

	// Not found in any table
	log.Debugf("post %s not found in any table", postID)
	return nil, gorm.ErrRecordNotFound
}

// deduplicateInteractionsByType de-duplicates interaction records by type
func (r *PostsRepo) deduplicateInteractionsByType(interactions []modelGorm.PostInteraction, interactionType string) []modelGorm.PostInteraction {
	if len(interactions) <= 1 {
		return interactions
	}

	if interactionType != constants.InteractionTypeLike {
		// Non-like types are not de-duplicated; return directly
		return interactions
	}

	// De-duplicate like types: keep only the latest record per author_pubkey
	dedupeMap := make(map[string]*modelGorm.PostInteraction)

	for i := range interactions {
		interaction := &interactions[i]
		if interaction.Type == constants.InteractionTypeLike {
			key := interaction.AuthorPubkey // use author_pubkey as the de-duplication key
			if existing, exists := dedupeMap[key]; !exists || interaction.InteractedAt > existing.InteractedAt {
				dedupeMap[key] = interaction
			}
		}
	}

	// Convert the de-duplicated records to a slice
	result := make([]modelGorm.PostInteraction, 0, len(dedupeMap))
	for _, interaction := range dedupeMap {
		result = append(result, *interaction)
	}

	log.Debugf("deduplicated %d %s interactions to %d unique interactions",
		len(interactions), interactionType, len(result))

	return result
}

// getAllAvailableInteractionTables gets all available interaction shard tables
func (r *PostsRepo) getAllAvailableInteractionTables() []string {
	var tables []string

	// Query all interaction shard tables in the database
	var tableNames []struct {
		TableName string `gorm:"column:table_name"`
	}

	// Try three different query methods to find the tables
	queries := []struct {
		name  string
		query string
		args  []interface{}
	}{
		{
			name:  "public schema",
			query: "SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_name LIKE 'post_interactions_%'",
			args:  []interface{}{},
		},
		{
			name:  "current database",
			query: "SELECT table_name FROM information_schema.tables WHERE table_catalog = ? AND table_name LIKE 'post_interactions_%'",
			args:  []interface{}{r.db.Migrator().CurrentDatabase()},
		},
		{
			name:  "all schemas",
			query: "SELECT table_name FROM information_schema.tables WHERE table_name LIKE 'post_interactions_%'",
			args:  []interface{}{},
		},
	}

	// Runs on every interaction-list request: one DEBUG line per call, with the query that answered and the first
	// error of a query that failed (the next query is tried).
	source := "none"
	var firstErr error
	for _, q := range queries {
		var currentTables []struct {
			TableName string `gorm:"column:table_name"`
		}

		var err error
		if len(q.args) > 0 {
			err = r.db.Raw(q.query, q.args...).Scan(&currentTables).Error
		} else {
			err = r.db.Raw(q.query).Scan(&currentTables).Error
		}

		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		if len(currentTables) > 0 {
			tableNames = currentTables
			source = q.name
			break
		}
	}

	for _, table := range tableNames {
		tables = append(tables, table.TableName)
	}

	// If no table is found, use the fallback
	if len(tables) == 0 {
		tables = r.checkPredefinedInteractionTables()
		source = "predefined names"
	}

	log.Debugf("interaction tables: found %d via %s (first query error: %v)", len(tables), source, firstErr)
	return tables
}

// checkPredefinedInteractionTables checks whether the predefined interaction table names exist (fallback)
func (r *PostsRepo) checkPredefinedInteractionTables() []string {
	var tables []string

	// Generate possible table names (based on common shard patterns)
	potentialTables := r.generatePotentialInteractionTableNames()

	// Check each table for existence
	for _, tableName := range potentialTables {
		if r.tableRouter.TableExistsInDB(tableName) {
			tables = append(tables, tableName)
		}
	}

	return tables
}

// generatePotentialInteractionTableNames generates possible interaction table names
func (r *PostsRepo) generatePotentialInteractionTableNames() []string {
	var tables []string

	// From 2020 to 2030, one shard for each February and August
	for year := 2020; year <= 2030; year++ {
		for _, month := range []int{2, 8} {
			tableName := fmt.Sprintf("post_interactions_%04d%02d", year, month)
			tables = append(tables, tableName)
		}
	}

	return tables
}

// CheckEventExists checks whether an event already exists (supports cross-shard-table queries)
func (r *PostsRepo) CheckEventExists(ctx context.Context, eventID string) (bool, error) {
	return r.CheckEventExistsByKind(ctx, eventID, -1) // -1 means check events of all kinds
}

// CheckEventExistsByKind checks whether an event of the given kind exists
func (r *PostsRepo) CheckEventExistsByKind(ctx context.Context, eventID string, kind int) (bool, error) {
	// Since we do not know which shard table the event is in, we need to search by time range
	// Here we search the shard tables of the last 5 years (the events checked are usually fairly recent)
	now := time.Now().UnixMilli()
	fiveYearAgo := time.Now().AddDate(-5, 0, 0).UnixMilli()

	// Get the list of possible table names
	tables := r.tableRouter.GetAllTablesInPeriod("events", fiveYearAgo, now)

	// A failed table is skipped (the event counts as absent there): one line per call
	var failures tableFailures
	defer func() { failures.log(len(tables), "check event %s exists", eventID) }()

	// Query table by table
	for _, tableName := range tables {
		// Check whether the table exists
		if !r.tableRouter.TableExistsInDB(tableName) {
			continue
		}

		var count int64
		var event modelGorm.Event
		event.SetTableName(tableName)

		query := r.db.WithContext(ctx).Model(&event).Table(tableName).
			Where("event_id = ? AND deleted_at IS NULL", eventID)

		// If an event kind is specified, add the kind filter
		if kind >= 0 {
			query = query.Where("kind = ?", kind)
		}

		err := query.Count(&count).Error

		if err != nil {
			failures.add(tableName, err)
			continue
		}

		if count > 0 {
			return true, nil
		}
	}

	return false, nil
}

// CreateInteraction creates an interaction (like, comment, etc.)
// extractRootPostID extracts the root post ID from the event tags
func extractRootPostID(tags [][]string) string {
	for _, tag := range tags {
		if len(tag) >= 3 && tag[0] == "e" && tag[2] == "root" {
			return tag[1]
		}
	}
	return ""
}

// convertKindToInteractionType converts the event kind to an interaction type
func convertKindToInteractionType(kind int) string {
	switch kind {
	case constants.EventKindComment:
		return constants.InteractionTypeComment
	case constants.EventKindLike:
		return constants.InteractionTypeLike
	default:
		return ""
	}
}

func (r *PostsRepo) CreateInteraction(ctx context.Context, request *req.InteractionEventSubmit, parentPost *modelGorm.PostInteraction, rootPost *modelGorm.Post) (*modelGorm.PostInteraction, error) {
	// Extract the required information from the event
	// Client errors: returned to the caller, which answers the request
	postID := extractRootPostID(request.Event.Tags)
	if postID == "" {
		log.Debugf("create interaction %s: no root post id in the event tags", request.Event.ID)
		return nil, errors.New("missing root post ID in event tags")
	}

	interactionType := convertKindToInteractionType(request.Event.Kind)
	if interactionType == "" {
		log.Debugf("create interaction %s: unsupported event kind %d", request.Event.ID, request.Event.Kind)
		return nil, fmt.Errorf("unsupported event kind: %d", request.Event.Kind)
	}

	// Use provided parentEventID or extract from tags
	var parentEventID string
	if parentPost != nil && parentPost.EventID != "" {
		parentEventID = parentPost.EventID
	}

	log.Debugf("create interaction %s: post_id=%s, type=%s, parent_event_id=%s",
		request.Event.ID, postID, interactionType, parentEventID)

	// Check whether the same event_id already exists, to avoid duplicate inserts
	existingInteraction, err := r.GetInteractionByIDIncludeDeleted(ctx, request.Event.ID)
	if err == nil && existingInteraction != nil {
		log.Debugf("interaction %s already exists, returning the existing record", request.Event.ID)
		return existingInteraction, nil
	}

	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Parse the interaction content
		var interactionContent req.PostContent
		if request.Event.Content != "" {
			if err := json.Unmarshal([]byte(request.Event.Content), &interactionContent); err != nil {
				log.Debugf("create interaction %s: parse content failed: %v", request.Event.ID, err)
				return err
			}
		}

		// Current timestamp (13-digit milliseconds)
		nowMs := time.Now().UnixMilli()

		// **Important: the actual creation time of the event decides the shard table**
		interactionTime := request.Event.CreatedAt * constants.SecondsToMilliseconds // convert to milliseconds

		// Make sure the sharded table exists (using the interaction event time).
		// Errors are returned to the caller, which logs them where it handles them.
		if err := r.tableRouter.EnsureTableExists("events", interactionTime); err != nil {
			log.Debugf("create interaction %s: ensure events table failed: %v", request.Event.ID, err)
			return err
		}
		if err := r.tableRouter.EnsureTableExists("post_interactions", interactionTime); err != nil {
			log.Debugf("create interaction %s: ensure post_interactions table failed: %v", request.Event.ID, err)
			return err
		}

		// Get the dynamic table name (using the interaction event time)
		eventsTable := r.tableRouter.GetTableName("events", interactionTime)
		interactionsTable := r.tableRouter.GetTableName("post_interactions", interactionTime)

		log.Debugf("create interaction %s: created_at=%d, interaction_time_ms=%d, server_now_ms=%d, events table %s, interactions table %s",
			request.Event.ID, request.Event.CreatedAt, interactionTime, nowMs, eventsTable, interactionsTable)

		// 2. Save the Event to the sharded table
		event := &modelGorm.Event{
			EventID:     request.Event.ID,
			Kind:        request.Event.Kind,
			Pubkey:      request.Event.Pubkey,
			CreatedAt:   request.Event.CreatedAt, // store the client's created_at as is
			Content:     request.Event.Content,
			Signature:   request.Event.Sig,
			Tags:        convertTagsToStringArray(request.Event.Tags),
			PublishedAt: nowMs, // use the current server time (milliseconds)
			UpdatedAt:   nowMs, // server processing time
		}
		event.SetTableName(eventsTable)

		if err := tx.Model(event).Table(eventsTable).Create(event).Error; err != nil {
			log.Debugf("create interaction %s: insert into %s failed: %v", request.Event.ID, eventsTable, err)
			return err
		}

		// 3. In the new architecture, request.PostID (EventID) is used directly as RootPostID
		// No extra query of the Post table is needed for validation

		// 4. Convert the media list format directly (comments may contain media) - keep the original structure
		var mediaList modelGorm.MediaList
		for _, media := range interactionContent.MediaList {
			// Store the original content and the parsed URL
			mediaItem := modelGorm.MediaItem{
				Type: media.Type, // use the numeric type directly, no conversion needed
			}

			// Try to extract the complete information from the original content
			var contentObj struct {
				URL       string `json:"url"`
				Width     *int64 `json:"width,omitempty"`
				Height    *int64 `json:"height,omitempty"`
				Duration  *int64 `json:"duration,omitempty"`
				Cover     string `json:"cover,omitempty"`
				Thumbnail string `json:"thumbnail,omitempty"`
				Size      *int64 `json:"size,omitempty"`
			}
			if err := json.Unmarshal([]byte(media.Content.String()), &contentObj); err == nil {
				// Content is a JSON object; extract all available properties
				mediaItem.URL = contentObj.URL
				mediaItem.Width = contentObj.Width
				mediaItem.Height = contentObj.Height
				// Convert the duration from seconds to milliseconds
				if contentObj.Duration != nil {
					durationMs := *contentObj.Duration * constants.SecondsToMilliseconds
					mediaItem.Duration = &durationMs
				}

				// If there is a non-empty cover field, set it as the cover URL
				if contentObj.Cover != "" {
					mediaItem.Cover = contentObj.Cover
				}
				if contentObj.Thumbnail != "" {
					mediaItem.Thumbnail = contentObj.Thumbnail
				}
			} else {
				// Content is a simple URL string
				mediaItem.URL = media.Content.String()
			}

			mediaList = append(mediaList, mediaItem)
		}

		// Get the author public key and event ID of the parent reply
		var parentPubkeyPtr *string
		var parentEventIDPtr *string
		if parentPost != nil && parentPost.AuthorPubkey != "" {
			parentPubkeyPtr = &parentPost.AuthorPubkey
		}
		if parentEventID != "" {
			parentEventIDPtr = &parentEventID
		}

		// 5. Save the PostInteraction to the sharded table
		interaction := &modelGorm.PostInteraction{
			EventID:       request.Event.ID,
			RootPostID:    postID,                // root post ID extracted from the tags
			RootPubkey:    rootPost.AuthorPubkey, // root post author
			ParentPubkey:  parentPubkeyPtr,       // author of the direct parent of the reply (NULL if none)
			ParentEventID: parentEventIDPtr,      // event ID of the direct parent of the reply
			AuthorPubkey:  request.Event.Pubkey,
			Type:          interactionType, // interaction type converted from the kind
			InteractedAt:  nowMs,           // use the current server time (milliseconds)
			UpdatedAt:     nowMs,           // server processing time
		}

		// Set the content (comments have content, likes are empty)
		if interactionContent.Content != "" {
			interaction.Content = &interactionContent.Content
		}

		// Set the media list
		if len(mediaList) > 0 {
			interaction.MediaList = mediaList
		}

		interaction.SetTableName(interactionsTable)

		if err := tx.Model(interaction).Table(interactionsTable).Create(interaction).Error; err != nil {
			log.Debugf("create interaction %s: insert into %s failed: %v", request.Event.ID, interactionsTable, err)
			return err
		}

		// 6. The transaction is complete; returning nil means success
		return nil
	})

	if err != nil {
		return nil, err
	}

	// After the transaction succeeds, query the data again to make sure the field values are correct
	var finalInteraction modelGorm.PostInteraction
	interactionTime := request.Event.CreatedAt * constants.SecondsToMilliseconds
	interactionsTable := r.tableRouter.GetTableName("post_interactions", interactionTime)
	finalInteraction.SetTableName(interactionsTable)

	err = r.db.WithContext(ctx).Table(interactionsTable).Where("event_id = ?", request.Event.ID).First(&finalInteraction).Error
	if err != nil {
		log.Debugf("create interaction %s: reload from %s failed: %v", request.Event.ID, interactionsTable, err)
		return nil, err
	}

	return &finalInteraction, nil
}

// GetBatchPostInteractions gets the interaction information (likes / comments) of multiple posts in batch
func (r *PostsRepo) GetBatchPostInteractions(
	ctx *apicontext.ApiContext,
	posts []modelGorm.Post,
) (map[string][]*modelGorm.PostInteraction, error) {
	ctx.Trace()

	// 1. Build the EventID list
	eventIDs := make([]string, 0, len(posts))
	for _, post := range posts {
		eventIDs = append(eventIDs, post.EventID)
	}

	if len(eventIDs) == 0 {
		return map[string][]*modelGorm.PostInteraction{}, nil
	}

	// Get the list of shard tables to query (using the configured time range)
	now := time.Now().UnixMilli()
	maxYearsAgo := time.Now().AddDate(-5, 0, 0).UnixMilli()
	tables := r.tableRouter.GetAllTablesInPeriod("post_interactions", maxYearsAgo, now)

	// Filter out the table names that exist
	var validTables []string
	for _, tableName := range tables {
		if r.tableRouter.TableExistsInDB(tableName) {
			validTables = append(validTables, tableName)
		}
	}

	if len(validTables) == 0 {
		return map[string][]*modelGorm.PostInteraction{}, nil
	}

	// Use a channel to collect the concurrent query results
	type queryResult struct {
		records   []modelGorm.PostInteraction
		tableName string
		err       error
	}

	resultChan := make(chan queryResult, len(validTables))
	done := make(chan struct{})

	// Start the concurrent queries
	for _, tableName := range validTables {
		go func(table string) {
			var records []modelGorm.PostInteraction
			err := r.db.WithContext(ctx).
				Table(table).
				Where("root_post_id IN ?", eventIDs).
				Where("deleted_at IS NULL").
				Find(&records).Error

			resultChan <- queryResult{
				records:   records,
				tableName: table,
				err:       err,
			}
		}(tableName)
	}

	// Start the timeout control
	go func() {
		<-time.After(5 * time.Second) // 5-second timeout
		close(done)
	}()

	// Collect all results. A failed table is skipped (partial results): one line per call.
	var allRecords []modelGorm.PostInteraction
	var failures tableFailures
	receivedCount := 0
	for {
		select {
		case result := <-resultChan:
			receivedCount++

			if result.err != nil {
				failures.add(result.tableName, result.err)
			} else {
				allRecords = append(allRecords, result.records...)
				log.Debugf("found %d interactions in table %s", len(result.records), result.tableName)
			}

			// If the results of all tables have been received, exit the loop
			if receivedCount >= len(validTables) {
				goto sortResults
			}

		case <-done:
			// Timeout; use the results collected so far
			log.Warnf("batch post interactions: query timeout, using partial results: posts=%d, tables answered=%d of %d",
				len(eventIDs), receivedCount, len(validTables))
			goto sortResults
		}
	}

sortResults:
	failures.log(len(validTables), "batch post interactions of %d posts (partial results returned)", len(eventIDs))

	// De-duplicate: by root_post_id + author_pubkey + type, keeping the record with the latest timestamp
	allRecords = r.deduplicateInteractions(allRecords)

	// Sort by RootPostID and interacted_at
	sort.Slice(allRecords, func(i, j int) bool {
		if allRecords[i].RootPostID != allRecords[j].RootPostID {
			return allRecords[i].RootPostID < allRecords[j].RootPostID
		}
		return allRecords[i].InteractedAt < allRecords[j].InteractedAt
	})

	result := make(map[string][]*modelGorm.PostInteraction)
	for _, record := range allRecords {
		// Use RootPostID (EventID) directly as the key
		result[record.RootPostID] = append(result[record.RootPostID], &record)
	}

	return result, nil
}

// GetFriendsPosts gets Moments posts page by page - uses the generic cross-shard query framework
// With applyViewScope=true the posts are filtered by friendCfgMap (author -> "friends may see the last N days", 0 = no
// limit); with false every post of the authors in friendList is returned, as before.
func (r *PostsRepo) GetFriendsPosts(
	ctx *apicontext.ApiContext,
	userPubkey string,
	limit int,
	cursor, direction string,
	friendList []string,
	friendCfgMap map[string]int,
	applyViewScope bool,
) ([]modelGorm.Post, error) {
	ctx.Trace()

	log.Debugf("get friends posts: user=%s, limit=%d, cursor=%s, direction=%s",
		logmask.Pubkey(userPubkey), limit, cursor, direction)

	var allPosts []modelGorm.Post

	// Parse the cursor post to get the time baseline
	var cursorTime int64
	cursorID := ""
	if cursor != "" {
		var cursorPost modelGorm.Post
		if err := r.findCursorPostInAllTables(ctx, cursor, &cursorPost); err != nil {
			// A stale cursor (record not found) or a failed lookup: returned to the caller
			log.Debugf("cursor post %s not found: %v", cursor, err)
			return nil, err
		}
		cursorTime = cursorPost.PublishedAt
		cursorID = cursorPost.EventID
		log.Debugf("cursor post %s: published_at=%d", cursor, cursorTime)
	} else {
		cursorTime = 0
	}

	forward := cursorID != "" && direction == constants.DirectionForward

	// Configure the cross-shard query
	queryConfig, err := r.buildQueryConfig("posts", cursorTime, direction)
	if err != nil {
		return nil, err
	}

	// Author condition: author_pubkey IN friendList without filtering; with filtering, authors grouped by their start time
	authorCond, authorArgs := "author_pubkey IN ?", []interface{}{friendList}
	if applyViewScope {
		authorCond, authorArgs = friendsViewScopeCondition(friendList, friendCfgMap, time.Now())
	}

	// Define the single-table query logic
	queryFunc := func(tableName string, db *gorm.DB, remainingLimit int) (interface{}, int, error) {
		query := db.Table(tableName).Where("deleted_at IS NULL")

		// Handle cursor pagination: the posts nearest the cursor, newer for forward and older for next
		if cursorID != "" {
			switch direction {
			case constants.DirectionForward, constants.DirectionNext:
				cond, args := postKeysetCondition(forward, cursorTime, cursorID)
				query = query.Where(cond, args...).Where(authorCond, authorArgs...)
			default:
				return nil, 0, xerror.ErrRequestParamsValidateError
			}
		} else {
			now := time.Now().UnixMilli()
			query = query.Where("published_at < ?", now).Where(authorCond, authorArgs...)
		}

		query = query.Order(postWalkOrder(forward)).Limit(remainingLimit * 2) // query some extra as a reserve for de-duplication

		var posts []modelGorm.Post
		err := query.Find(&posts).Error
		if err != nil {
			return nil, 0, err
		}

		return posts, len(posts), nil
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQueryWithLimit(
		ctx.Context,
		r.db,
		*queryConfig,
		limit,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQueryWithLimit skips failed tables (and logs them)
		log.Debugf("cross-shard query for posts failed: %v", err)
		return nil, err
	}

	// Merge the results
	for _, result := range results {
		if posts, ok := result.([]modelGorm.Post); ok {
			allPosts = append(allPosts, posts...)
		}
	}

	// Keep the limit posts nearest the cursor, returned newest first
	allPosts = nearestPosts(allPosts, limit, forward)

	log.Debugf("get friends posts: user=%s, returned %d posts", logmask.Pubkey(userPubkey), len(allPosts))
	return allPosts, nil
}

// GetUserPosts gets the post list of a given user (supports pagination) - uses the generic cross-shard query framework
func (r *PostsRepo) GetUserPosts(
	ctx *apicontext.ApiContext,
	targetPubkey string,
	limit int,
	cursor, direction string,
	viewScopeDays int,
	isMediaNotEmpty bool,
) ([]modelGorm.Post, error) {
	ctx.Trace()

	log.Debugf("get user posts: target=%s, limit=%d, cursor=%s, direction=%s",
		logmask.Pubkey(targetPubkey), limit, cursor, direction)

	var allPosts []modelGorm.Post

	// Build the query time range
	now := time.Now()
	var startTime int64
	endTime := time.Now().UnixMilli()
	if viewScopeDays < 0 {
		log.Errorf("invalid friends view scope value for pubkey %s", logmask.Pubkey(targetPubkey))
		return nil, xerror.ErrPrivacyInvalidScopeValue
	} else if viewScopeDays == 0 {
		startTime = 0
	} else {
		startTime = now.AddDate(0, 0, -viewScopeDays).UnixMilli()
	}

	// Parse the cursor post to get the time baseline
	var cursorTime int64
	cursorID := ""
	if cursor != "" {
		var cursorPost modelGorm.Post
		if err := r.findCursorPostInAllTables(ctx, cursor, &cursorPost); err != nil {
			// A stale cursor (record not found) or a failed lookup: returned to the caller
			log.Debugf("cursor post %s not found: %v", cursor, err)
			return nil, err
		}
		cursorTime = cursorPost.PublishedAt
		cursorID = cursorPost.EventID
		log.Debugf("cursor post %s: published_at=%d", cursor, cursorTime)
	} else {
		cursorTime = 0
	}

	forward := cursor != "" && direction == constants.DirectionForward

	// Configure the cross-shard query
	var queryConfig *infra.CrossShardQueryConfig
	var err error
	if cursorTime < startTime {
		queryConfig, err = r.buildQueryConfig("posts", startTime, direction)
		if err != nil {
			return nil, err
		}
	} else {
		queryConfig, err = r.buildQueryConfig("posts", cursorTime, direction)
		if err != nil {
			return nil, err
		}
	}

	// Define the single-table query logic
	queryFunc := func(tableName string, db *gorm.DB, remainingLimit int) (interface{}, int, error) {
		query := db.Table(tableName).
			Where("deleted_at IS NULL").
			Where("author_pubkey = ?", targetPubkey)

		if isMediaNotEmpty {
			query = query.Where("media_list IS NOT NULL")
		}

		// Handle cursor pagination
		if cursor != "" {
			switch direction {
			case constants.DirectionForward:
				if cursorTime < startTime {
					query = query.Where("published_at >= ?", startTime)
				} else {
					cond, args := postKeysetCondition(true, cursorTime, cursorID)
					query = query.Where(cond, args...)
				}
			case constants.DirectionNext:
				if cursorTime < startTime {
					return nil, 0, nil
				} else {
					cond, args := postKeysetCondition(false, cursorTime, cursorID)
					query = query.Where(cond, args...).Where("published_at >= ?", startTime)
				}
			default:
				return nil, 0, xerror.ErrRequestParamsValidateError
			}
		} else {
			query = query.Where("published_at <= ? AND published_at >= ?", endTime, startTime)
		}

		query = query.Order(postWalkOrder(forward)).Limit(remainingLimit)

		var posts []modelGorm.Post
		err := query.Find(&posts).Error
		if err != nil {
			return nil, 0, err
		}

		return posts, len(posts), nil
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQueryWithLimit(
		ctx.Context,
		r.db,
		*queryConfig,
		2*limit,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQueryWithLimit skips failed tables (and logs them)
		log.Debugf("cross-shard query for posts failed: %v", err)
		return nil, err
	}

	// Merge the results
	for _, result := range results {
		if posts, ok := result.([]modelGorm.Post); ok {
			allPosts = append(allPosts, posts...)
		}
	}

	// Keep the limit posts nearest the cursor (de-duplicated), returned newest first
	uniquePosts := nearestPosts(allPosts, limit, forward)

	log.Debugf("get user posts: target=%s, returned %d posts", logmask.Pubkey(targetPubkey), len(uniquePosts))
	return uniquePosts, nil
}

// postKeysetCondition selects the posts after the cursor post in the walk direction: newer ones when forward, older
// ones otherwise. Posts are ordered by (published_at, event_id), so equal timestamps are neither repeated nor skipped.
func postKeysetCondition(forward bool, cursorTime int64, cursorID string) (string, []interface{}) {
	if forward {
		return `(published_at > ? OR (published_at = ? AND event_id COLLATE "C" > ?))`, []interface{}{cursorTime, cursorTime, cursorID}
	}

	return `(published_at < ? OR (published_at = ? AND event_id COLLATE "C" < ?))`, []interface{}{cursorTime, cursorTime, cursorID}
}

// postWalkOrder orders a shard query from the cursor outwards: ascending when forward (nearest newer first), otherwise
// descending.
func postWalkOrder(forward bool) string {
	if forward {
		return `published_at ASC, event_id COLLATE "C" ASC`
	}

	return `published_at DESC, event_id COLLATE "C" DESC`
}

// postNewer orders posts newest first by (published_at, event_id); event_id is compared byte-wise like COLLATE "C".
func postNewer(a, b modelGorm.Post) bool {
	if a.PublishedAt != b.PublishedAt {
		return a.PublishedAt > b.PublishedAt
	}

	return a.EventID > b.EventID
}

// nearestPosts de-duplicates the merged shard results, keeps the limit posts nearest the cursor (the oldest of the newer
// posts when forward, the newest otherwise) and returns them newest first.
func nearestPosts(posts []modelGorm.Post, limit int, forward bool) []modelGorm.Post {
	sort.Slice(posts, func(i, j int) bool {
		if forward {
			return postNewer(posts[j], posts[i])
		}

		return postNewer(posts[i], posts[j])
	})

	seen := make(map[string]bool, len(posts))
	unique := make([]modelGorm.Post, 0, len(posts))

	for _, post := range posts {
		if !seen[post.EventID] {
			seen[post.EventID] = true
			unique = append(unique, post)
		}
	}

	if len(unique) > limit {
		unique = unique[:limit]
	}

	if forward {
		slices.Reverse(unique)
	}

	return unique
}

// buildQueryConfig builds the query configuration
func (r *PostsRepo) buildQueryConfig(baseTable string, cursorTime int64, direction string) (*infra.CrossShardQueryConfig, error) {
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli()

	config := &infra.CrossShardQueryConfig{
		BaseTable:   baseTable,
		TimeColumn:  "published_at",
		Direction:   "desc", // newest to oldest by default
		MaxTables:   10,     // query at most 10 tables
		OrderByTime: true,
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
	}

	switch direction {
	case constants.DirectionForward:
		// Page up: query content newer than the cursor
		config.StartTime = &cursorTime
		config.EndTime = &now
		config.Direction = "asc" // query from oldest to newest
	case constants.DirectionNext:
		// Page down: query content older than the cursor
		config.StartTime = &threeYearsAgo
		config.EndTime = &cursorTime
		config.Direction = "desc" // query from newest to oldest
	default:
		return config, nil
	}

	return config, nil
}

// GetStrangerPosts gets the post list of a given non-friend user - uses the generic cross-shard query framework
func (r *PostsRepo) GetStrangerPosts(
	ctx *apicontext.ApiContext,
	targetPubkey string,
	countLimit, viewScopeDays int,
	isMediaNotEmpty bool,
) ([]modelGorm.Post, error) {
	ctx.Trace()

	var allPosts []modelGorm.Post
	// Build the query time range
	now := time.Now()
	var startTime int64
	endTime := now.UnixMilli()
	if viewScopeDays < 0 {
		log.Errorf("invalid friends view scope value for pubkey %s", logmask.Pubkey(targetPubkey))
		return nil, xerror.ErrPrivacyInvalidScopeValue
	} else if viewScopeDays == 0 {
		startTime = time.Time{}.UnixMilli()
	} else {
		startTime = now.AddDate(0, 0, -viewScopeDays).UnixMilli()
	}

	// Build the query configuration
	queryConfig := &infra.CrossShardQueryConfig{
		BaseTable:   "posts",
		TimeColumn:  "published_at",
		Direction:   "desc", // newest first
		MaxTables:   10,
		OrderByTime: true,
		StartTime:   &startTime,
		EndTime:     &endTime,
	}

	// Define the single-table query function
	queryFunc := func(tableName string, db *gorm.DB, remainingLimit int) (interface{}, int, error) {
		query := db.Table(tableName).
			Where("deleted_at IS NULL").
			Where("author_pubkey = ?", targetPubkey).
			Where("published_at >= ?", startTime)

		if isMediaNotEmpty {
			query = query.Where("media_list IS NOT NULL")
		}

		query = query.Order("published_at DESC").
			Limit(remainingLimit)

		var posts []modelGorm.Post
		err := query.Find(&posts).Error
		if err != nil {
			return nil, 0, err
		}
		return posts, len(posts), nil
	}

	// Execute the cross-table query
	results, err := r.tableRouter.CrossShardQueryWithLimit(
		ctx.Context,
		r.db,
		*queryConfig,
		2*countLimit,
		queryFunc,
	)
	if err != nil {
		return nil, err
	}

	// Merge the results and de-duplicate
	seen := make(map[string]bool)
	for _, result := range results {
		if posts, ok := result.([]modelGorm.Post); ok {
			for _, post := range posts {
				if !seen[post.EventID] {
					allPosts = append(allPosts, post)
					seen[post.EventID] = true
				}
			}
		}
	}

	// Final sort
	sort.Slice(allPosts, func(i, j int) bool {
		return allPosts[i].PublishedAt > allPosts[j].PublishedAt
	})

	// Limit the count
	if len(allPosts) > countLimit {
		allPosts = allPosts[:countLimit]
	}

	return allPosts, nil
}

// convertTagsToStringArray converts the tags format
func convertTagsToStringArray(tags [][]string) []string {
	var result []string
	for _, tag := range tags {
		if len(tag) > 0 {
			// Serialize each tag array to a JSON string
			if tagBytes, err := json.Marshal(tag); err == nil {
				result = append(result, string(tagBytes))
			}
		}
	}
	return result
}

// findCursorPostInAllTables looks for the cursor post in all possible shard tables (queries multiple periods concurrently)
func (r *PostsRepo) findCursorPostInAllTables(ctx *apicontext.ApiContext, cursor string, cursorPost *modelGorm.Post) error {
	now := time.Now().UnixMilli()
	maxQueryPeriods := r.queryLimits.MaxQueryPeriods // use the configured maximum number of query periods

	// Generate the list of table names to query
	var tableNames []string
	currentTime := now
	for i := 0; i < maxQueryPeriods; i++ {
		tableName := r.tableRouter.GetTableName("posts", currentTime)
		if r.tableRouter.TableExistsInDB(tableName) {
			tableNames = append(tableNames, tableName)
		}
		// Advance one period (6 months)
		currentTime = time.UnixMilli(currentTime).AddDate(0, -6, 0).UnixMilli()
	}

	if len(tableNames) == 0 {
		return gorm.ErrRecordNotFound
	}

	// Use a channel to collect the results
	type queryResult struct {
		post      modelGorm.Post
		tableName string
		err       error
	}

	resultChan := make(chan queryResult, len(tableNames))
	done := make(chan struct{})

	// Start the concurrent queries
	for _, tableName := range tableNames {
		go func(table string) {
			var post modelGorm.Post
			err := r.db.WithContext(ctx.Context).
				Table(table).
				Where("event_id = ?", cursor).
				First(&post).Error

			resultChan <- queryResult{
				post:      post,
				tableName: table,
				err:       err,
			}
		}(tableName)
	}

	// Start the timeout control
	go func() {
		<-time.After(5 * time.Second) // 5-second timeout
		close(done)
	}()

	// Collect the results. A failed table is skipped (the cursor counts as absent there): one line per call.
	var failures tableFailures
	defer func() { failures.log(len(tableNames), "find cursor post %s", cursor) }()
	receivedCount := 0
	for {
		select {
		case result := <-resultChan:
			receivedCount++

			if result.err == nil {
				// Found the cursor post
				*cursorPost = result.post
				log.Debugf("found cursor post %s in table %s", cursor, result.tableName)
				return nil
			}
			failures.add(result.tableName, result.err)

			// If the results of all tables have been received, exit the loop
			if receivedCount >= len(tableNames) {
				log.Debugf("cursor post %s not found in any table", cursor)
				return gorm.ErrRecordNotFound
			}

		case <-done:
			// Timeout: returned to the caller, which logs it where it handles it
			log.Debugf("find cursor post %s: timeout after %d of %d tables", cursor, receivedCount, len(tableNames))
			return fmt.Errorf("query timeout")
		}
	}
}

// MarkEventAsDeleted marks an event as deleted (soft delete)
func (r *PostsRepo) MarkEventAsDeleted(ctx context.Context, eventID string, deleteTime int64) error {
	log.Debugf("mark event as deleted: event_id=%s", eventID)

	// Use the cross-shard query framework to search for the shard table that holds the event
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli()

	// Configure the cross-shard query
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "events",
		TimeColumn:  "published_at",
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
		Direction:   "desc",
		MaxTables:   20,
		OrderByTime: false,
	}

	// Query function - finds the event and marks it as deleted
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		// First check whether the event exists and is not deleted
		var count int64
		err := db.Table(tableName).
			Where("event_id = ? AND deleted_at IS NULL", eventID).
			Count(&count).Error

		if err != nil {
			return nil, err
		}

		if count == 0 {
			// The event does not exist or is already deleted; return a record-not-found error
			return nil, gorm.ErrRecordNotFound
		}

		// The event exists; update the deletion state
		result := db.Table(tableName).
			Where("event_id = ? AND deleted_at IS NULL", eventID).
			Updates(map[string]interface{}{
				"deleted_at": deleteTime,
				"updated_at": deleteTime,
			})

		if result.Error != nil {
			return nil, result.Error
		}

		if result.RowsAffected > 0 {
			log.Debugf("marked event %s as deleted in table %s", eventID, tableName)
			return true, nil
		}

		return nil, gorm.ErrRecordNotFound
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for event %s failed: %v", eventID, err)
		return err
	}

	// Check whether the event was marked successfully
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if success, ok := result.Records.(bool); ok && success {
				return nil
			}
		}
	}

	// Not found in any table, or the update failed: returned to the caller, which logs it where it handles it
	log.Debugf("event %s not found in any table", eventID)
	return gorm.ErrRecordNotFound
}

// MarkPostAsDeleted marks a post as deleted (soft delete)
func (r *PostsRepo) MarkPostAsDeleted(ctx context.Context, postID string, authorPubkey string, deleteTime int64) error {
	log.Debugf("mark post as deleted: post_id=%s, author=%s", postID, logmask.Pubkey(authorPubkey))

	// Look up the existing post (including deleted posts)
	post, err := r.GetPostByIDIncludeDeleted(ctx, postID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		// Only treat it as an error when it is not "record not found"; returned to the caller
		log.Debugf("mark post %s as deleted: lookup failed: %v", postID, err)
		return err
	}

	if post == nil {
		// The post does not exist; create a placeholder record in the deleted state
		return r.createDeletedPlaceholder(ctx, postID, authorPubkey, deleteTime)
	}

	// Check whether the post is already deleted
	if post.DeletedAt != nil {
		log.Debugf("post %s is already deleted, skipping deletion", postID)
		return nil // already deleted; return success directly
	}

	// The post exists and is not deleted; update it to the deleted state
	postsTable := r.tableRouter.GetTableName("posts", post.PublishedAt)

	result := r.db.WithContext(ctx).Table(postsTable).
		Where("event_id = ?", postID).
		Updates(map[string]interface{}{
			"deleted_at": deleteTime,
			"updated_at": deleteTime,
		})

	if result.Error != nil {
		log.Debugf("mark post %s as deleted: update of %s failed: %v", postID, postsTable, result.Error)
		return result.Error
	}

	// Also mark the corresponding publish event in the events table as deleted
	if err := r.MarkEventAsDeleted(ctx, postID, deleteTime); err != nil {
		// If the events table update fails, log a warning without affecting the main flow,
		// because the posts table is already marked deleted, which is the primary deletion state
		log.Warnf("post %s marked as deleted, but marking its publish event as deleted failed: %v", postID, err)
	}

	log.Debugf("marked post %s as deleted", postID)
	return nil
}

// createDeletedPlaceholder creates a placeholder record in the deleted state
func (r *PostsRepo) createDeletedPlaceholder(ctx context.Context, postID string, authorPubkey string, deleteTime int64) error {
	log.Debugf("create deleted placeholder for post %s", postID)

	nowMs := time.Now().UnixMilli() // current server time

	// Make sure the posts shard table exists
	if err := r.tableRouter.EnsureTableExists("posts", deleteTime); err != nil {
		log.Debugf("create deleted placeholder for post %s: ensure posts table failed: %v", postID, err)
		return err
	}

	postsTable := r.tableRouter.GetTableName("posts", deleteTime)

	// Create a minimal placeholder record
	post := &modelGorm.Post{
		EventID:      postID,
		AuthorPubkey: authorPubkey,
		Content:      "", // empty content, to be filled in later
		MediaList:    modelGorm.MediaList{},
		Visibility:   publicPostVisibility(), // same as the publish endpoint
		PublishedAt:  nowMs,                  // use the current server time
		UpdatedAt:    nowMs,                  // use the current server time
		DeletedAt:    &nowMs,                 // mark as deleted, using the current server time
	}

	if err := r.db.WithContext(ctx).Table(postsTable).Create(post).Error; err != nil {
		log.Debugf("create deleted placeholder for post %s: insert into %s failed: %v", postID, postsTable, err)
		return err
	}

	log.Debugf("created deleted placeholder for post %s", postID)
	return nil
}

// GetInteractionByID gets an interaction record by ID
func (r *PostsRepo) GetInteractionByID(ctx context.Context, interactionID string) (*modelGorm.PostInteraction, error) {
	// Use the cross-shard query framework to search for the interaction record
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli()

	// Configure the cross-shard query
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "post_interactions",
		TimeColumn:  "interacted_at",
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
		Direction:   "desc",
		MaxTables:   20,
		OrderByTime: false,
	}

	// Query function
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var interaction modelGorm.PostInteraction
		err := db.Table(tableName).
			Where("event_id = ? AND deleted_at IS NULL", interactionID).
			First(&interaction).Error

		if err == nil {
			log.Debugf("found interaction %s in table %s", interactionID, tableName)
			return &interaction, nil
		}

		// Errors other than "record not found" are logged once per query by CrossShardQuery
		return nil, err
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for interaction %s failed: %v", interactionID, err)
		return nil, err
	}

	// Find the first successful result
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if interaction, ok := result.Records.(*modelGorm.PostInteraction); ok {
				return interaction, nil
			}
		}
	}

	return nil, gorm.ErrRecordNotFound
}

// GetInteractionsByEventIDs gets the interaction records of the given eventIDs in batch
func (r *PostsRepo) GetInteractionsByEventIDs(ctx context.Context, eventIDs []string) ([]modelGorm.PostInteraction, error) {
	if len(eventIDs) == 0 {
		return []modelGorm.PostInteraction{}, nil
	}

	// Run the cross-shard query over a one-year time range
	now := time.Now().UnixMilli()
	oneYearAgo := time.Now().AddDate(-1, 0, 0).UnixMilli()

	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "post_interactions",
		TimeColumn:  "interacted_at",
		StartTime:   &oneYearAgo,
		EndTime:     &now,
		Direction:   "desc",
		MaxTables:   12,
		OrderByTime: false, // no sorting needed, for better performance
	}

	var allInteractions []modelGorm.PostInteraction

	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var interactions []modelGorm.PostInteraction

		err := db.Table(tableName).
			Where("event_id IN ? AND deleted_at IS NULL", eventIDs).
			Find(&interactions).Error

		if err != nil {
			// Logged once per query by CrossShardQuery
			return nil, err
		}

		log.Debugf("found %d interactions in table %s", len(interactions), tableName)
		return interactions, nil
	}

	results, err := r.tableRouter.CrossShardQuery(ctx, r.db, queryConfig, queryFunc)
	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for %d interactions failed: %v", len(eventIDs), err)
		return nil, err
	}

	// Merge all results
	for _, result := range results {
		if interactions, ok := result.Records.([]modelGorm.PostInteraction); ok {
			allInteractions = append(allInteractions, interactions...)
		}
	}

	log.Debugf("found %d interactions for %d event ids", len(allInteractions), len(eventIDs))
	return allInteractions, nil
}

// MarkInteractionAsDeleted marks an interaction as deleted
// Errors are returned to the caller, which logs them where it handles them; the DEBUG lines name the failed step.
func (r *PostsRepo) MarkInteractionAsDeleted(ctx context.Context, interactionID string, pubkey string, deleteTime int64) (*modelGorm.PostInteraction, error) {
	// First find the shard table that holds the interaction record
	interaction, err := r.GetInteractionByID(ctx, interactionID)
	if err != nil {
		log.Debugf("mark interaction %s as deleted: lookup failed: %v", interactionID, err)
		return nil, err
	}

	// Use the creation time of the interaction to determine the shard table
	interactionTime := interaction.InteractedAt
	interactionsTable := r.tableRouter.GetTableName("post_interactions", interactionTime)
	eventsTable := r.tableRouter.GetTableName("events", interactionTime)

	// Begin the transaction
	tx := r.db.WithContext(ctx).Begin()
	if tx.Error != nil {
		log.Debugf("mark interaction %s as deleted: begin transaction failed: %v", interactionID, tx.Error)
		return nil, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			// The panic is not re-raised (unchanged behaviour: the transaction is rolled back and the function
			// returns nil, nil); it is logged with its stack.
			log.RecoveredPanic("mark interaction "+interactionID+" as deleted", r)
			tx.Rollback()
		}
	}()

	// 1. Update the record in the interactions table
	result := tx.Table(interactionsTable).
		Where("event_id = ? AND author_pubkey = ? AND deleted_at IS NULL", interactionID, pubkey).
		Update("deleted_at", deleteTime)

	if result.Error != nil {
		tx.Rollback()
		log.Debugf("mark interaction %s as deleted: update of %s failed: %v", interactionID, interactionsTable, result.Error)
		return nil, result.Error
	}

	if result.RowsAffected == 0 {
		tx.Rollback()
		log.Debugf("mark interaction %s as deleted: no row of user %s in %s (not the author, or already deleted)",
			interactionID, logmask.Pubkey(pubkey), interactionsTable)
		return nil, gorm.ErrRecordNotFound
	}

	// 2. Update the record in the events table (note: interactionID is actually the event_id, so match on the event_id field)
	result = tx.Table(eventsTable).
		Where("event_id = ? AND pubkey = ? AND deleted_at IS NULL", interactionID, pubkey).
		Update("deleted_at", deleteTime)

	if result.Error != nil {
		tx.Rollback()
		log.Debugf("mark interaction %s as deleted: update of %s failed: %v", interactionID, eventsTable, result.Error)
		return nil, result.Error
	}

	// Query the updated interaction
	var updatedInteraction modelGorm.PostInteraction
	if err := tx.Table(interactionsTable).
		Where("event_id = ? AND author_pubkey = ?", interactionID, pubkey).
		First(&updatedInteraction).Error; err != nil {
		tx.Rollback()
		log.Debugf("mark interaction %s as deleted: reload from %s failed: %v", interactionID, interactionsTable, err)
		return nil, err
	}

	// 3. Special handling of like-type interactions
	var additionalLikes int64
	if updatedInteraction.Type == constants.InteractionTypeLike {
		// Step 4a: clean up the user's other like records for this post (in the current shard table)
		result := tx.Table(interactionsTable).
			Where("root_post_id = ? AND author_pubkey = ? AND type = ? AND deleted_at IS NULL AND event_id != ?",
				updatedInteraction.RootPostID, pubkey, constants.InteractionTypeLike, interactionID).
			Update("deleted_at", deleteTime)

		if result.Error != nil {
			tx.Rollback()
			log.Debugf("mark interaction %s as deleted: removing the other likes of post %s from %s failed: %v",
				interactionID, updatedInteraction.RootPostID, interactionsTable, result.Error)
			return nil, result.Error
		}

		additionalLikes = result.RowsAffected

		// Step 4b: clean up the corresponding events records
		if additionalLikes > 0 {
			result = tx.Table(eventsTable).
				Where("pubkey = ? AND kind = ? AND deleted_at IS NULL AND event_id != ?",
					pubkey, constants.EventKindLike, interactionID).
				Update("deleted_at", deleteTime)

			if result.Error != nil {
				// Do not roll back the transaction, because this is a cleanup operation
				log.Warnf("mark interaction %s as deleted: cleaning up the other like events of user %s in %s failed: %v",
					interactionID, logmask.Pubkey(pubkey), eventsTable, result.Error)
			}
		}
	}

	// Commit the transaction
	if err := tx.Commit().Error; err != nil {
		log.Debugf("mark interaction %s as deleted: commit failed: %v", interactionID, err)
		return nil, err
	}

	log.Debugf("marked interaction %s as deleted: type=%s, post_id=%s, user=%s, other likes removed=%d",
		interactionID, updatedInteraction.Type, updatedInteraction.RootPostID, logmask.Pubkey(pubkey), additionalLikes)

	return &updatedInteraction, nil
}

// CreateReply creates a reply to a comment
func (r *PostsRepo) CreateReply(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post, parentPost *modelGorm.PostInteraction) error {
	request := &req.InteractionEventSubmit{
		Event: *event,
	}

	_, err := r.CreateInteraction(ctx, request, parentPost, rootPost)
	return err
}

// CreateComment creates a comment
func (r *PostsRepo) CreateComment(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post) error {
	request := &req.InteractionEventSubmit{
		Event: *event,
	}

	_, err := r.CreateInteraction(ctx, request, nil, rootPost)
	return err
}

// CreateLike creates a like
func (r *PostsRepo) CreateLike(ctx context.Context, event *req.NostrEvent, rootPost *modelGorm.Post) error {
	request := &req.InteractionEventSubmit{
		Event: *event,
	}

	_, err := r.CreateInteraction(ctx, request, nil, rootPost)
	return err
}

// CheckLikeExists checks whether the user has already liked
func (r *PostsRepo) CheckLikeExists(ctx context.Context, eventID string, pubkey string) (bool, error) {
	// Use the cross-shard query framework to search for like records
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli()

	// Configure the cross-shard query
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "post_interactions",
		TimeColumn:  "interacted_at",
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
		Direction:   "desc",
		MaxTables:   20,
		OrderByTime: false,
	}

	// Query function
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var count int64
		err := db.Table(tableName).
			Where("event_id = ? AND author_pubkey = ? AND type = ? AND deleted_at IS NULL",
				eventID, pubkey, constants.InteractionTypeLike).
			Count(&count).Error

		if err != nil {
			return nil, err
		}

		return count > 0, nil
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for the like %s failed: %v", eventID, err)
		return false, err
	}

	// Check whether any shard found a like record
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if exists, ok := result.Records.(bool); ok && exists {
				return true, nil
			}
		}
	}

	return false, nil
}

// GetInteractionByIDIncludeDeleted gets an interaction record by ID (including deleted ones)
func (r *PostsRepo) GetInteractionByIDIncludeDeleted(ctx context.Context, interactionID string) (*modelGorm.PostInteraction, error) {
	// Use the cross-shard query framework to search for the interaction record
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli()

	// Configure the cross-shard query
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "post_interactions",
		TimeColumn:  "interacted_at",
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
		Direction:   "desc",
		MaxTables:   20,
		OrderByTime: false,
	}

	// Query function (including deleted records)
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var interaction modelGorm.PostInteraction
		err := db.Table(tableName).
			Unscoped(). // include soft-deleted records
			Where("event_id = ?", interactionID).
			First(&interaction).Error

		if err == nil {
			log.Debugf("found interaction %s in table %s", interactionID, tableName)
			return &interaction, nil
		}

		// Errors other than "record not found" are logged once per query by CrossShardQuery
		return nil, err
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for interaction %s failed: %v", interactionID, err)
		return nil, err
	}

	// Find the first successful result
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if interaction, ok := result.Records.(*modelGorm.PostInteraction); ok {
				return interaction, nil
			}
		}
	}

	return nil, gorm.ErrRecordNotFound
}

// GetLikeInteraction gets a user's like record
func (r *PostsRepo) GetLikeInteraction(ctx context.Context, eventID string, pubkey string) (*modelGorm.PostInteraction, error) {
	// Use the cross-shard query framework to search for like records
	now := time.Now().UnixMilli()
	threeYearsAgo := time.Now().AddDate(-3, 0, 0).UnixMilli()

	// Configure the cross-shard query
	queryConfig := infra.CrossShardQueryConfig{
		BaseTable:   "post_interactions",
		TimeColumn:  "interacted_at",
		StartTime:   &threeYearsAgo,
		EndTime:     &now,
		Direction:   "desc",
		MaxTables:   20,
		OrderByTime: false,
	}

	// Query function
	queryFunc := func(tableName string, db *gorm.DB) (interface{}, error) {
		var interaction modelGorm.PostInteraction
		err := db.Table(tableName).
			Where("event_id = ? AND author_pubkey = ? AND type = ? AND deleted_at IS NULL",
				eventID, pubkey, constants.InteractionTypeLike).
			First(&interaction).Error

		if err == nil {
			log.Debugf("found like from %s for event %s in table %s", logmask.Pubkey(pubkey), eventID, tableName)
			return &interaction, nil
		}

		// Errors other than "record not found" are logged once per query by CrossShardQuery
		return nil, err
	}

	// Execute the cross-shard query
	results, err := r.tableRouter.CrossShardQuery(
		ctx,
		r.db,
		queryConfig,
		queryFunc,
	)

	if err != nil {
		// Not reached today: CrossShardQuery reports per-table errors in the results (and logs them)
		log.Debugf("cross-shard query for the like of %s on %s failed: %v", logmask.Pubkey(pubkey), eventID, err)
		return nil, err
	}

	// Find the first successful result
	for _, result := range results {
		if result.Error == nil && result.Records != nil {
			if interaction, ok := result.Records.(*modelGorm.PostInteraction); ok {
				return interaction, nil
			}
		}
	}

	return nil, gorm.ErrRecordNotFound
}

// GetPostInteractionsPaginated returns up to limit interactions of a post next to the cursor, in ascending time order
// (old -> new). Without a cursor it starts at the oldest interaction. direction "next" (or empty) returns the ones after
// the cursor and "forward" the ones before it, in both cases the ones nearest the cursor. Interactions are ordered by
// (interacted_at, event_id), so equal timestamps are neither repeated nor skipped. NextCursor continues in the same
// direction (the newest item of the page for next, the oldest for forward) and HasMore reports whether more follow.
func (r *PostsRepo) GetPostInteractionsPaginated(ctx context.Context, postID string, limit int32, cursor string, direction string, interactionType string) (*modelGorm.PaginatedInteractionsResult, error) {
	log.Debugf("get post interactions: post_id=%s, limit=%d, cursor=%s, direction=%s, type=%s", postID, limit, cursor, direction, interactionType)

	empty := &modelGorm.PaginatedInteractionsResult{Items: []modelGorm.PostInteraction{}}
	if limit <= 0 {
		return empty, nil
	}

	tables := r.getAllAvailableInteractionTables()
	if len(tables) == 0 {
		return empty, nil
	}

	sort.Strings(tables)

	backward := direction == constants.DirectionForward

	// The cursor must be an interaction of this post
	var cursorTime int64
	cursorID := ""
	if cursor != "" {
		var cursorInteraction *modelGorm.PostInteraction

		for _, tableName := range tables {
			if !r.tableRouter.TableExistsInDB(tableName) {
				continue
			}

			var interaction modelGorm.PostInteraction
			if err := r.db.Table(tableName).Where("event_id = ? AND deleted_at IS NULL", cursor).First(&interaction).Error; err == nil {
				cursorInteraction = &interaction
				break
			}
		}

		// Client errors (a stale or foreign cursor): answered by the caller
		if cursorInteraction == nil {
			log.Debugf("cursor interaction %s not found", cursor)
			return nil, xerror.ErrRequestParamsValidateError
		}

		if cursorInteraction.RootPostID != postID {
			log.Debugf("cursor interaction %s does not belong to post %s", cursor, postID)
			return nil, xerror.ErrRequestParamsValidateError
		}

		cursorTime = cursorInteraction.InteractedAt
		cursorID = cursorInteraction.EventID
	}

	// event_id is compared byte-wise (COLLATE "C"), the same order as interactionBefore
	order := `interacted_at ASC, event_id COLLATE "C" ASC`
	if backward {
		order = `interacted_at DESC, event_id COLLATE "C" DESC`
	}

	// Every table returns its limit+1 interactions nearest the cursor; the merged list decides the page and hasMore
	fetch := int(limit) + 1
	var nearest []modelGorm.PostInteraction

	for _, tableName := range tables {
		if !r.tableRouter.TableExistsInDB(tableName) {
			continue
		}

		query := r.db.Table(tableName).Where("root_post_id = ? AND deleted_at IS NULL", postID)
		if interactionType != "" {
			query = query.Where("type = ?", interactionType)
		}

		if cursorID != "" {
			if backward {
				query = query.Where(`(interacted_at < ? OR (interacted_at = ? AND event_id COLLATE "C" < ?))`, cursorTime, cursorTime, cursorID)
			} else {
				query = query.Where(`(interacted_at > ? OR (interacted_at = ? AND event_id COLLATE "C" > ?))`, cursorTime, cursorTime, cursorID)
			}
		}

		var rows []modelGorm.PostInteraction
		if err := query.Order(order).Limit(fetch).Find(&rows).Error; err != nil {
			// Returned to the caller, which logs it where it handles it
			log.Debugf("get post interactions of %s: query of %s failed: %v", postID, tableName, err)
			return nil, err
		}

		nearest = append(nearest, rows...)
	}

	// Nearest the cursor first
	sort.Slice(nearest, func(i, j int) bool {
		if backward {
			return interactionBefore(nearest[j], nearest[i])
		}

		return interactionBefore(nearest[i], nearest[j])
	})

	hasMore := len(nearest) > int(limit)
	if hasMore {
		nearest = nearest[:limit]
	}

	nextCursor := ""
	if len(nearest) > 0 {
		nextCursor = nearest[len(nearest)-1].EventID
	}

	// De-duplicate like types (only when querying the like type)
	if interactionType == constants.InteractionTypeLike {
		nearest = r.deduplicateInteractionsByType(nearest, constants.InteractionTypeLike)
	}

	// The page itself is in ascending time order
	sort.Slice(nearest, func(i, j int) bool { return interactionBefore(nearest[i], nearest[j]) })

	result := &modelGorm.PaginatedInteractionsResult{
		Items:      nearest,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}

	log.Debugf("get post interactions of %s: returning %d items, has_more=%t, next_cursor=%s", postID, len(result.Items), result.HasMore, result.NextCursor)

	return result, nil
}

// interactionBefore orders interactions by (interacted_at, event_id).
func interactionBefore(a, b modelGorm.PostInteraction) bool {
	if a.InteractedAt != b.InteractedAt {
		return a.InteractedAt < b.InteractedAt
	}

	return a.EventID < b.EventID
}

// deduplicateInteractions de-duplicates interaction records
// De-duplication rule: records with the same root_post_id + author_pubkey + type are duplicates
// Detail rule: take the record with the largest interacted_at timestamp
func (r *PostsRepo) deduplicateInteractions(interactions []modelGorm.PostInteraction) []modelGorm.PostInteraction {
	if len(interactions) <= 1 {
		return interactions
	}

	// Use a map to store the de-duplicated records; the key is the de-duplication identifier
	dedupeMap := make(map[string]*modelGorm.PostInteraction)
	result := make([]modelGorm.PostInteraction, 0)

	for i := range interactions {
		interaction := &interactions[i]
		// Apply the de-duplication logic only to records with type == "like"
		if interaction.Type == "like" {
			dedupeKey := fmt.Sprintf("%s|%s|%s", interaction.RootPostID, interaction.AuthorPubkey, interaction.Type)
			if existing, exists := dedupeMap[dedupeKey]; !exists || interaction.InteractedAt > existing.InteractedAt {
				dedupeMap[dedupeKey] = interaction
			}
		} else {
			// Non-like types go directly into the result
			result = append(result, *interaction)
		}
	}

	// Convert the de-duplicated records to a slice
	for _, interaction := range dedupeMap {
		result = append(result, *interaction)
	}

	log.Debugf("deduplicated %d interactions to %d unique interactions",
		len(interactions), len(result))

	return result
}

// GetPostInteractionsWithinYears concurrently gets all interaction records of a post within the given number of years
// Suited to scenarios that need the complete interaction history, such as the notification system checking whether a user has interacted
func (r *PostsRepo) GetPostInteractionsWithinYears(ctx context.Context, postID string, years, months, days int) (*modelGorm.PostInteractionsResult, error) {
	// Calculate the time range: from now back to the given number of years
	now := time.Now().UnixMilli()
	startTime := time.Now().AddDate(-years, -months, -days).UnixMilli()

	// Generate all interaction table names within this time range
	tables := r.getInteractionTablesInRange(startTime, now)
	if len(tables) == 0 {
		log.Warnf("no interaction tables found for %d years range", years)
		return &modelGorm.PostInteractionsResult{
			Interactions: []modelGorm.PostInteraction{},
			LikesCount:   0,
			RepliesCount: 0,
		}, nil
	}

	log.Debugf("get interactions of post %s: querying %d tables within %d years", postID, len(tables), years)

	// Query all tables concurrently
	type tableResult struct {
		tableName    string
		interactions []modelGorm.PostInteraction
		err          error
	}

	resultChan := make(chan tableResult, len(tables))

	// Start the concurrent queries
	for _, tableName := range tables {
		go func(table string) {
			var interactions []modelGorm.PostInteraction

			// Check whether the table exists
			if !r.tableRouter.TableExistsInDB(table) {
				resultChan <- tableResult{tableName: table, interactions: nil, err: nil}
				return
			}

			// Query all interaction records in this table (no count limit, the complete data is needed)
			err := r.db.WithContext(ctx).Table(table).
				Where("root_post_id = ?", postID).
				Order("interacted_at ASC"). // sort by time in ascending order
				Find(&interactions).Error

			if err != nil {
				// Logged once per call by the collector below
				resultChan <- tableResult{tableName: table, interactions: nil, err: err}
				return
			}

			resultChan <- tableResult{tableName: table, interactions: interactions, err: nil}
		}(tableName)
	}

	// Collect all results
	var allInteractions []modelGorm.PostInteraction
	var failures tableFailures

	for i := 0; i < len(tables); i++ {
		result := <-resultChan
		if result.err != nil {
			failures.add(result.tableName, result.err)
			continue
		}
		if result.interactions != nil {
			allInteractions = append(allInteractions, result.interactions...)
		}
	}

	// If all table queries fail, return an error (the caller logs it; the first table error is part of its text)
	if failures.count() > 0 && len(allInteractions) == 0 {
		return nil, fmt.Errorf("failed to query interactions from all tables: %v", failures.firstError())
	}
	// Some tables failed: partial results are returned, so the failures are logged here
	failures.log(len(tables), "get interactions of post %s (partial results returned)", postID)

	// Sort by time (ascending, keeping the historical order)
	sort.Slice(allInteractions, func(i, j int) bool {
		return allInteractions[i].InteractedAt < allInteractions[j].InteractedAt
	})

	// Count the likes and comments
	likesCount := 0
	repliesCount := 0
	for _, interaction := range allInteractions {
		switch interaction.Type {
		case constants.InteractionTypeLike:
			likesCount++
		case constants.InteractionTypeComment:
			repliesCount++
		}
	}

	log.Debugf("get interactions of post %s: %d interactions (likes: %d, replies: %d)",
		postID, len(allInteractions), likesCount, repliesCount)

	return &modelGorm.PostInteractionsResult{
		Interactions: allInteractions,
		LikesCount:   likesCount,
		RepliesCount: repliesCount,
	}, nil
}

// GetUserInteractedPostsWithinYears concurrently gets the list of posts a user interacted with within the given number of years
// Optimized for the notification system; returns a de-duplicated list of post IDs
func (r *PostsRepo) GetUserInteractedPostsWithinYears(
	ctx context.Context,
	authorPubkey string,
	years int,
) ([]string, map[string]*modelGorm.Post, error) {
	now := time.Now().UnixMilli()
	startTime := time.Now().AddDate(-years, 0, 0).UnixMilli()

	// First reuse the existing logic to get the root_post_id of all tables (before de-duplication)
	tables := r.getInteractionTablesInRange(startTime, now)
	if len(tables) == 0 {
		log.Warnf("no interaction tables for %d years", years)
		return []string{}, map[string]*modelGorm.Post{}, nil
	}

	type tableResult struct {
		tableName string
		postIDs   []string
		err       error
	}
	resCh := make(chan tableResult, len(tables))

	for _, tbl := range tables {
		tbl := tbl
		go func() {
			// Table existence check
			if !r.tableRouter.TableExistsInDB(tbl) {
				resCh <- tableResult{tableName: tbl}
				return
			}
			var interactions []struct {
				RootPostID string `gorm:"column:root_post_id"`
				DeletedAt  *int64 `gorm:"column:deleted_at"`
			}
			err := r.db.WithContext(ctx).Table(tbl).
				Select("DISTINCT root_post_id, deleted_at").
				Where(`author_pubkey = ? 
					AND root_pubkey != ? 
					AND root_post_id != '' 
					AND interacted_at BETWEEN ? AND ?`,
					authorPubkey, authorPubkey, startTime, now).
				Find(&interactions).Error
			if err != nil {
				// Logged once per call by the collector below
				resCh <- tableResult{tableName: tbl, err: err}
				return
			}
			var ids []string
			for _, it := range interactions {
				if it.DeletedAt == nil && it.RootPostID != "" {
					ids = append(ids, it.RootPostID)
				}
			}
			resCh <- tableResult{tableName: tbl, postIDs: ids}
		}()
	}

	var allIDs []string
	var failures tableFailures
	for i := 0; i < len(tables); i++ {
		rx := <-resCh
		if rx.err != nil {
			failures.add(rx.tableName, rx.err)
			continue
		}
		allIDs = append(allIDs, rx.postIDs...)
	}
	uniquePostIDs := r.deduplicatePostIDs(allIDs)
	log.Debugf("interacted posts of user %s: %d unique posts from %d ids",
		logmask.Pubkey(authorPubkey), len(uniquePostIDs), len(allIDs))

	// If it failed completely (the caller logs it; the first table error is part of its text)
	if failures.count() > 0 && len(uniquePostIDs) == 0 {
		return nil, nil, fmt.Errorf("failed to query post IDs from all tables: %v", failures.firstError())
	}
	// Some tables failed: partial results are returned, so the failures are logged here
	failures.log(len(tables), "interacted posts of user %s (partial results returned)", logmask.Pubkey(authorPubkey))
	if len(uniquePostIDs) == 0 {
		return []string{}, map[string]*modelGorm.Post{}, nil
	}

	// ===== Get the post details and build postMap =====
	postMap := make(map[string]*modelGorm.Post, len(uniquePostIDs))
	var postMapMu sync.Mutex

	// Infer the possibly involved posts_* shard tables (half-year shards) from the time range
	nowPost := time.Now().UnixMilli()
	startTimePost := time.Now().AddDate(-years, 0, 0).UnixMilli()
	postTables := r.getPostTablesInRange(startTimePost, nowPost)
	if len(postTables) == 0 {
		log.Warnf("no post tables found for %d years range", years)
		return []string{}, map[string]*modelGorm.Post{}, nil
	}

	sem := make(chan struct{}, 10)
	type postTblResult struct {
		tableName string
		err       error
	}
	postResCh := make(chan postTblResult, len(postTables))

	// Split the ids into batches to avoid an overly long IN
	chunks := r.chunkIDs(uniquePostIDs, 200)

	for _, pt := range postTables {
		pt := pt
		go func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if !r.tableRouter.TableExistsInDB(pt) {
				postResCh <- postTblResult{}
				return
			}

			for _, batch := range chunks {
				var rows []modelGorm.Post
				if err := r.db.WithContext(ctx).Table(pt).
					Where("event_id IN (?)", batch).
					Find(&rows).Error; err != nil {
					// Logged once per call by the collector below
					postResCh <- postTblResult{tableName: pt, err: err}
					return
				}
				for i := range rows {
					p := rows[i]
					postMapMu.Lock()
					if _, exists := postMap[p.EventID]; !exists {
						postMap[p.EventID] = &modelGorm.Post{
							ID:            p.ID,
							EventID:       p.EventID,
							AuthorPubkey:  p.AuthorPubkey,
							Content:       p.Content,
							ArticleInfo:   p.ArticleInfo,
							MediaList:     p.MediaList,
							RemindPubkeys: append(pq.StringArray(nil), p.RemindPubkeys...),
							Visibility:    p.Visibility,
							PublishedAt:   p.PublishedAt,
							UpdatedAt:     p.UpdatedAt,
							DeletedAt:     r.copyInt64Ptr(p.DeletedAt),
						}
					}
					postMapMu.Unlock()
				}
			}
			postResCh <- postTblResult{}
		}()
	}

	// Wait for all posts_* table queries to finish
	var postFailures tableFailures
	for i := 0; i < len(postTables); i++ {
		if rx := <-postResCh; rx.err != nil {
			postFailures.add(rx.tableName, rx.err)
		}
	}

	// The posts of the failed tables are missing from postMap (partial results returned)
	postFailures.log(len(postTables), "posts interacted with by user %s: got %d of %d posts",
		logmask.Pubkey(authorPubkey), len(postMap), len(uniquePostIDs))

	return uniquePostIDs, postMap, nil
}

func (r *PostsRepo) chunkIDs(ids []string, size int) [][]string {
	if size <= 0 || len(ids) == 0 {
		return nil
	}
	var out [][]string
	for i := 0; i < len(ids); i += size {
		j := i + size
		if j > len(ids) {
			j = len(ids)
		}
		out = append(out, ids[i:j])
	}
	return out
}

func (r *PostsRepo) copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// deduplicatePostIDs de-duplicates a list of post IDs
func (r *PostsRepo) deduplicatePostIDs(postIDs []string) []string {
	seen := make(map[string]bool)
	var unique []string

	for _, postID := range postIDs {
		if postID != "" && !seen[postID] {
			seen[postID] = true
			unique = append(unique, postID)
		}
	}

	return unique
}

// getInteractionTablesInRange gets the interaction table names within a time range (by the 02/08 half-year sharding rule)
func (r *PostsRepo) getInteractionTablesInRange(startTime, endTime int64) []string {
	if endTime < startTime {
		return nil
	}

	unique := make(map[string]struct{})

	loc := time.UTC
	start := time.UnixMilli(startTime).In(loc)
	end := time.UnixMilli(endTime).In(loc)

	// Align to 00:00 on the 1st of the month, so that the boundary calculation is stable
	t := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, loc)

	for !t.After(end) {
		year := t.Year()
		month := int(t.Month())

		var tableYear int
		var suffix string
		if month >= 8 || month == 1 {
			// August to December, and January (January belongs to the 08 segment of the previous year)
			if month == 1 {
				tableYear = year - 1
			} else {
				tableYear = year
			}
			suffix = "08"
		} else {
			// February to July
			tableYear = year
			suffix = "02"
		}

		name := fmt.Sprintf("post_interactions_%d%s", tableYear, suffix)
		unique[name] = struct{}{}

		// Jump to the next shard boundary: from the 08 segment to the 02 segment of the next year; from the 02 segment to the 08 segment of the same year
		if suffix == "08" {
			// Currently in August to December or January
			if month == 1 {
				// January -> February of the same year
				t = time.Date(year, time.February, 1, 0, 0, 0, 0, loc)
			} else {
				// August to December -> February of the next year
				t = time.Date(year+1, time.February, 1, 0, 0, 0, 0, loc)
			}
		} else {
			// Currently in February to July -> August of the same year
			t = time.Date(year, time.August, 1, 0, 0, 0, 0, loc)
		}
	}

	// Output the ordered result
	result := make([]string, 0, len(unique))
	for k := range unique {
		result = append(result, k)
	}
	sort.Strings(result)
	return result
}

// getPostTablesInRange gets the post table names within a time range (by the 02/08 half-year sharding rule)
func (r *PostsRepo) getPostTablesInRange(startTime, endTime int64) []string {
	if endTime < startTime {
		return nil
	}

	unique := make(map[string]struct{})

	loc := time.UTC
	start := time.UnixMilli(startTime).In(loc)
	end := time.UnixMilli(endTime).In(loc)

	// Align to 00:00 on the 1st of the month, so that the boundary calculation is stable
	t := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, loc)

	for !t.After(end) {
		year := t.Year()
		month := int(t.Month())

		var tableYear int
		var suffix string
		if month >= 8 || month == 1 {
			// August to December, and January (January belongs to the 08 segment of the previous year)
			if month == 1 {
				tableYear = year - 1
			} else {
				tableYear = year
			}
			suffix = "08"
		} else {
			// February to July
			tableYear = year
			suffix = "02"
		}

		name := fmt.Sprintf("posts_%d%s", tableYear, suffix)
		unique[name] = struct{}{}

		// Jump to the next shard boundary: from the 08 segment to the 02 segment of the next year; from the 02 segment to the 08 segment of the same year
		if suffix == "08" {
			// Currently in August to December or January
			if month == 1 {
				// January -> February of the same year
				t = time.Date(year, time.February, 1, 0, 0, 0, 0, loc)
			} else {
				// August to December -> February of the next year
				t = time.Date(year+1, time.February, 1, 0, 0, 0, 0, loc)
			}
		} else {
			// Currently in February to July -> August of the same year
			t = time.Date(year, time.August, 1, 0, 0, 0, 0, loc)
		}
	}

	// Output the ordered result
	result := make([]string, 0, len(unique))
	for k := range unique {
		result = append(result, k)
	}
	sort.Strings(result)
	return result
}

// GetUserLikeInteractionsForPost gets all like interaction records of a given user on a given post
// Used to determine a user's like history, including the complete records of likes and unlikes
func (r *PostsRepo) GetUserLikeInteractionsForPost(ctx *apicontext.ApiContext, userPubkey, postID string, years int) ([]modelGorm.PostInteraction, error) {
	ctx.Trace()
	if userPubkey == "" || postID == "" {
		return nil, fmt.Errorf("userPubkey and postID cannot be empty")
	}

	// Calculate the time range: from now back to the given number of years
	now := time.Now().UnixMilli()
	startTime := time.Now().AddDate(-years, 0, 0).UnixMilli()

	// Generate all interaction table names within this time range
	tables := r.getInteractionTablesInRange(startTime, now)
	if len(tables) == 0 {
		log.Warnf("no interaction tables found for %d years range", years)
		return []modelGorm.PostInteraction{}, nil
	}

	log.Debugf("likes of user %s on post %s: querying %d tables within %d years",
		logmask.Pubkey(userPubkey), postID, len(tables), years)

	// Query all tables concurrently
	type tableResult struct {
		tableName    string
		interactions []modelGorm.PostInteraction
		err          error
	}

	resultChan := make(chan tableResult, len(tables))

	// Start the concurrent queries
	for _, tableName := range tables {
		go func(table string) {
			var interactions []modelGorm.PostInteraction

			// Check whether the table exists
			if !r.tableRouter.TableExistsInDB(table) {
				resultChan <- tableResult{tableName: table, interactions: nil, err: nil}
				return
			}

			// Query the like records of the given user on the given post in this table
			err := r.db.WithContext(ctx).Table(table).
				Where("root_post_id = ? AND author_pubkey = ? AND type = ? AND interacted_at >= ? AND interacted_at <= ?",
								postID, userPubkey, constants.InteractionTypeLike, startTime, now).
				Order("interacted_at ASC"). // sort by time in ascending order
				Find(&interactions).Error

			if err != nil {
				// Logged once per call by the collector below
				resultChan <- tableResult{tableName: table, interactions: nil, err: err}
				return
			}

			resultChan <- tableResult{tableName: table, interactions: interactions, err: nil}
		}(tableName)
	}

	// Collect all results
	var allInteractions []modelGorm.PostInteraction
	var failures tableFailures

	for i := 0; i < len(tables); i++ {
		result := <-resultChan
		if result.err != nil {
			failures.add(result.tableName, result.err)
			continue
		}
		if result.interactions != nil {
			allInteractions = append(allInteractions, result.interactions...)
		}
	}

	// If all table queries fail, return an error (the caller handles it; the first table error is part of its text)
	if failures.count() > 0 && len(allInteractions) == 0 {
		return nil, fmt.Errorf("failed to query like interactions from all tables: %v", failures.firstError())
	}
	// Some tables failed: partial results are returned, so the failures are logged here
	failures.log(len(tables), "likes of user %s on post %s (partial results returned)", logmask.Pubkey(userPubkey), postID)

	// Sort by time (ascending, keeping the historical order)
	sort.Slice(allInteractions, func(i, j int) bool {
		return allInteractions[i].InteractedAt < allInteractions[j].InteractedAt
	})

	log.Debugf("likes of user %s on post %s: %d interactions",
		logmask.Pubkey(userPubkey), postID, len(allInteractions))

	return allInteractions, nil
}

// GetPostsInteractionsForSetInRange
// Batch query: for a set of root_post_id values, returns their interaction records within [startMs, endMs] (in ascending time order).
func (r *PostsRepo) GetPostsInteractionsForSetInRange(
	ctx *apicontext.ApiContext,
	postIDs []string,
	startMs, endMs int64,
	orderBy string,
) ([]modelGorm.PostInteraction, error) {
	ctx.Trace()

	if len(postIDs) == 0 || endMs < startMs {
		return []modelGorm.PostInteraction{}, nil
	}

	// The half-year shard tables that cover this time window
	tables := r.getInteractionTablesInRange(startMs, endMs)
	if len(tables) == 0 {
		return []modelGorm.PostInteraction{}, nil
	}

	// CTE: targets(root_post_id) takes the target post set in one go
	var sb strings.Builder
	sb.WriteString(`WITH targets AS (SELECT unnest(?::text[]) AS root_post_id) `)

	// UNION ALL over every shard table, selecting only the necessary fields
	var args []any
	args = append(args, pq.Array(postIDs)) // the first argument goes to the CTE
	first := true
	for _, tbl := range tables {
		if !r.tableRouter.TableExistsInDB(tbl) {
			continue
		}
		if !first {
			sb.WriteString(" UNION ALL ")
		}
		first = false
		sb.WriteString(fmt.Sprintf(
			`SELECT root_post_id, event_id, author_pubkey, type, content, media_list,
			        interacted_at, deleted_at, parent_pubkey
			   FROM %s
			  WHERE root_post_id IN (SELECT root_post_id FROM targets)
			    AND interacted_at > ?
			    AND interacted_at <= ?`, tbl))
		args = append(args, startMs, endMs)
	}
	if first {
		// No valid shard table at all
		return []modelGorm.PostInteraction{}, nil
	}

	// Final ORDER
	sb.WriteString(" ORDER BY interacted_at")
	if orderBy == "desc" {
		sb.WriteString(" DESC")
	} else {
		sb.WriteString(" ASC")
	}
	sql := sb.String()

	var out []modelGorm.PostInteraction
	if err := r.db.WithContext(ctx.Context).Raw(sql, args...).Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// GetUserPostsContentWithinYears concurrently gets the list of a user's posts within the given number of years
func (r *PostsRepo) GetUserPostsContentWithinYears(ctx context.Context, pubkey string, years int) ([]modelGorm.Post, error) {
	log.Debugf("get posts content of user %s within %d years", logmask.Pubkey(pubkey), years)

	// Calculate the time range: from now back to the given number of years
	now := time.Now().UnixMilli()
	startTime := time.Now().AddDate(-years, 0, 0).UnixMilli()

	// Generate all post table names within this time range
	tables := r.getPostTablesInRange(startTime, now)
	if len(tables) == 0 {
		log.Warnf("no post tables found for %d years range", years)
		return []modelGorm.Post{}, nil
	}

	log.Debugf("get posts content of user %s: querying %d tables", logmask.Pubkey(pubkey), len(tables))

	// Query all tables concurrently
	type tableResult struct {
		tableName string
		rows      []modelGorm.Post
		err       error
	}

	resultChan := make(chan tableResult, len(tables))

	// Start the concurrent queries
	for _, tableName := range tables {
		tbl := tableName
		go func(table string) {
			// Check whether the table exists
			if !r.tableRouter.TableExistsInDB(tbl) {
				resultChan <- tableResult{tableName: tbl}
				return
			}

			// Query all post records of the user in this table
			var posts []modelGorm.Post
			err := r.db.WithContext(ctx).
				Table(tbl).
				Where(`author_pubkey = ? AND deleted_at IS NULL AND published_at BETWEEN ? AND ?`,
					pubkey, startTime, now).
				Find(&posts).Error
			if err != nil {
				// Logged once per call by the collector below
				resultChan <- tableResult{tableName: tbl, err: err}
				return
			}

			resultChan <- tableResult{tableName: tbl, rows: posts}
		}(tableName)
	}

	// Collect all results
	var failures tableFailures
	var successfulTables int
	byEvent := make(map[string]modelGorm.Post, 1024)
	for i := 0; i < len(tables); i++ {
		res := <-resultChan
		if res.err != nil {
			failures.add(res.tableName, res.err)
			continue
		}
		successfulTables++

		for _, p := range res.rows {
			if old, ok := byEvent[p.EventID]; !ok {
				byEvent[p.EventID] = p
			} else {
				// Keep the record that was updated later
				if p.UpdatedAt > old.UpdatedAt {
					byEvent[p.EventID] = p
				}
			}
		}
	}

	if failures.count() > 0 && len(byEvent) == 0 {
		// Returned to the caller, which logs it where it handles it; the first table error is part of its text
		log.Debugf("get posts content of user %s: all %d tables failed", logmask.Pubkey(pubkey), len(tables))
		return nil, fmt.Errorf("failed to query posts from all tables: %v", failures.firstError())
	}
	// Some tables failed: partial results are returned, so the failures are logged here
	failures.log(len(tables), "get posts content of user %s (partial results returned)", logmask.Pubkey(pubkey))

	out := make([]modelGorm.Post, 0, len(byEvent))
	for _, v := range byEvent {
		out = append(out, v)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].PublishedAt > out[j].PublishedAt
	})

	log.Debugf("get posts content of user %s: %d unique posts from %d tables (range %d~%d)",
		logmask.Pubkey(pubkey), len(out), successfulTables, startTime, now)

	return out, nil
}
