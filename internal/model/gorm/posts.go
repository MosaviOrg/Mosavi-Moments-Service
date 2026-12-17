package gorm

import (
	"database/sql/driver"
	"encoding/json"
	"errors"

	"github.com/lib/pq"
)

// Event is the Nostr event table - stores the complete original event
type Event struct {
	ID          int64          `gorm:"primaryKey;autoIncrement" json:"id"`
	EventID     string         `gorm:"not null;size:64;index:idx_events_event_id" json:"event_id"` // unique constraint removed, now an ordinary index
	Kind        int            `gorm:"not null;index:idx_events_kind" json:"kind"`
	Pubkey      string         `gorm:"not null;size:64;index:idx_events_pubkey" json:"pubkey"`
	CreatedAt   int64          `gorm:"not null;column:created_at" json:"created_at"` // stores the client's created_at as is (10-digit Unix timestamp in seconds)
	Content     string         `gorm:"type:text" json:"content"`
	Signature   string         `gorm:"not null;size:128" json:"sig"`
	Tags        pq.StringArray `gorm:"type:text[]" json:"tags"`
	PublishedAt int64          `gorm:"column:published_at" json:"publishedAt"`             // 13-digit millisecond timestamp of when the server first added it
	UpdatedAt   int64          `gorm:"column:updated_at" json:"updatedAt"`                 // 13-digit millisecond timestamp of every change
	DeletedAt   *int64         `gorm:"index;column:deleted_at" json:"deletedAt,omitempty"` // 13-digit millisecond timestamp of deletion

	// Dynamic table name support
	tableName string `gorm:"-" json:"-"`
}

func (e Event) TableName() string {
	if e.tableName != "" {
		return e.tableName
	}
	return "events"
}

// SetTableName sets the dynamic table name
func (e *Event) SetTableName(tableName string) {
	e.tableName = tableName
}

// Post is the main post table - stores the parsed post content
type Post struct {
	ID            int64          `gorm:"primaryKey;autoIncrement" json:"id"`
	EventID       string         `gorm:"index:idx_posts_event_id;not null;size:64" json:"eventId"`
	AuthorPubkey  string         `gorm:"index:idx_posts_author_pubkey;not null;size:64" json:"authorPubkey"`
	Content       string         `gorm:"not null;default:''" json:"content"`
	ArticleInfo   *ArticleInfo   `gorm:"type:jsonb" json:"articleInfo"`
	MediaList     MediaList      `gorm:"type:jsonb" json:"mediaList"`
	RemindPubkeys pq.StringArray `gorm:"type:text[]" json:"remindPubkeys,omitempty"`
	Visibility    PostVisibility `gorm:"type:jsonb" json:"visibility"`
	PublishedAt   int64          `gorm:"index:idx_posts_published_at;not null" json:"publishedAt"` // 13-digit millisecond timestamp of when the server first added it
	UpdatedAt     int64          `gorm:"autoUpdateTime:milli;column:updated_at" json:"updatedAt"`  // 13-digit millisecond timestamp of every change
	DeletedAt     *int64         `gorm:"index;column:deleted_at" json:"deletedAt,omitempty"`       // 13-digit millisecond timestamp of deletion

	// Dynamic table name support
	tableName string `gorm:"-" json:"-"`
}

func (p Post) TableName() string {
	if p.tableName != "" {
		return p.tableName
	}
	return "posts"
}

// SetTableName sets the dynamic table name
func (p *Post) SetTableName(tableName string) {
	p.tableName = tableName
}

// PostInteraction is the post interaction table - stores likes, comments and other interactions in one place
type PostInteraction struct {
	ID            int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	EventID       string    `gorm:"index:idx_interactions_event_id;not null;size:64" json:"eventId"`               // interaction event ID (body.event.id)
	RootPostID    string    `gorm:"index:idx_interactions_root_post_id;not null;size:64" json:"rootPostId"`        // root post ID (path parameter postId)
	ParentEventID *string   `gorm:"index:idx_interactions_parent_event_id;size:64" json:"parentEventId,omitempty"` // event ID of the comment being replied to (path parameter replyId)
	AuthorPubkey  string    `gorm:"index:idx_interactions_author_pubkey;not null;size:64" json:"authorPubkey"`     // public key of the author who performed the interaction
	RootPubkey    string    `gorm:"index:idx_interactions_root_pubkey;not null;size:64" json:"rootPubkey"`         // public key of the root post author
	ParentPubkey  *string   `gorm:"index:idx_interactions_parent_pubkey;size:64" json:"parentPubkey,omitempty"`    // public key of the author of the parent reply
	Type          string    `gorm:"index:idx_interactions_type;not null" json:"type"`                              // like, comment
	Content       *string   `gorm:"type:text" json:"content,omitempty"`                                            // comment content, empty for likes
	MediaList     MediaList `gorm:"type:jsonb" json:"mediaList,omitempty"`                                         // media in the comment
	InteractedAt  int64     `gorm:"index:idx_interactions_interacted_at;not null" json:"interactedAt"`             // 13-digit millisecond timestamp
	UpdatedAt     int64     `gorm:"autoUpdateTime:milli;column:updated_at" json:"updatedAt"`                       // 13-digit millisecond timestamp of every change
	DeletedAt     *int64    `gorm:"index;column:deleted_at" json:"deletedAt,omitempty"`                            // 13-digit millisecond timestamp of deletion

	// Dynamic table name support
	tableName string `gorm:"-" json:"-"`
}

func (pi PostInteraction) TableName() string {
	if pi.tableName != "" {
		return pi.tableName
	}
	return "post_interactions"
}

// SetTableName sets the dynamic table name
func (pi *PostInteraction) SetTableName(tableName string) {
	pi.tableName = tableName
}

// MediaList is the media list
type MediaList []MediaItem

// MediaItem is the media item structure
type MediaItem struct {
	Type      int    `json:"type"`                // 1=image, 2=video, 3=audio
	URL       string `json:"url"`                 // URL of the media file
	Width     *int64 `json:"width,omitempty"`     // width (pixels, images / videos only)
	Height    *int64 `json:"height,omitempty"`    // height (pixels, images / videos only)
	Duration  *int64 `json:"duration,omitempty"`  // duration (milliseconds, audio / video only)
	Cover     string `json:"cover,omitempty"`     // cover image URL (mainly for videos)
	Thumbnail string `json:"thumbnail,omitempty"` // thumbnail URL
}

// ArticleInfo is the article information
type ArticleInfo struct {
	Title     string `json:"title,omitempty"`
	Picture   string `json:"picture,omitempty"`
	Name      string `json:"name,omitempty"`
	ArticleId string `json:"articleId,omitempty"`
	AccountId string `json:"accountId,omitempty"`
}

// IsEmpty: all fields are empty, which is treated as no article information provided
func (ai ArticleInfo) IsEmpty() bool {
	return ai.Title == "" && ai.Picture == "" &&
		ai.Name == "" && ai.ArticleId == "" && ai.AccountId == ""
}

// IsComplete: client rendering requires all fields to be present
func (ai ArticleInfo) IsComplete() bool {
	return ai.Title != "" && ai.Picture != "" &&
		ai.Name != "" && ai.ArticleId != "" && ai.AccountId != ""
}

// PostVisibility is the post visibility setting
type PostVisibility struct {
	Scope          string   `json:"scope"` // public, friends, private, include, exclude
	IncludePubkeys []string `json:"includePubkeys,omitempty"`
	ExcludePubkeys []string `json:"excludePubkeys,omitempty"`
}

// Value implements the driver.Valuer interface for MediaList
func (ml MediaList) Value() (driver.Value, error) {
	return json.Marshal(ml)
}

// Scan implements the sql.Scanner interface for MediaList
func (ml *MediaList) Scan(value interface{}) error {
	if value == nil {
		*ml = MediaList{}
		return nil
	}

	switch v := value.(type) {
	case []byte:
		return json.Unmarshal(v, ml)
	case string:
		return json.Unmarshal([]byte(v), ml)
	default:
		return errors.New("cannot scan MediaList")
	}
}

// PostInteractionsResult is the interaction data and statistics of a post
type PostInteractionsResult struct {
	Interactions []PostInteraction `json:"interactions"` // interaction data list
	LikesCount   int               `json:"likesCount"`   // total number of likes
	RepliesCount int               `json:"repliesCount"` // total number of comments
}

// PaginatedInteractionsResult is the paginated interaction result structure
type PaginatedInteractionsResult struct {
	Items      []PostInteraction `json:"items"`
	HasMore    bool              `json:"hasMore"`
	NextCursor string            `json:"nextCursor"`
}

// Value implements the driver.Valuer interface for PostVisibility
func (pv PostVisibility) Value() (driver.Value, error) {
	return json.Marshal(pv)
}

// Scan implements the sql.Scanner interface for PostVisibility
func (pv *PostVisibility) Scan(value interface{}) error {
	if value == nil {
		*pv = PostVisibility{}
		return nil
	}

	switch v := value.(type) {
	case []byte:
		return json.Unmarshal(v, pv)
	case string:
		return json.Unmarshal([]byte(v), pv)
	default:
		return errors.New("cannot scan PostVisibility")
	}
}

// Value implements the driver.Valuer interface for ArticleInfo
func (ai ArticleInfo) Value() (driver.Value, error) {
	return json.Marshal(ai)
}

// Scan implements the sql.Scanner interface for ArticleInfo
func (ai *ArticleInfo) Scan(value interface{}) error {
	if value == nil {
		*ai = ArticleInfo{}
		return nil
	}

	switch v := value.(type) {
	case []byte:
		return json.Unmarshal(v, ai)
	case string:
		return json.Unmarshal([]byte(v), ai)
	default:
		return errors.New("cannot scan ArticleInfo")
	}
}
