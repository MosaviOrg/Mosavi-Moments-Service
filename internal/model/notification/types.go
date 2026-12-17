package notification

import "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"

// ForwardNotification is the forward request structure
type ForwardNotification struct {
	Category      string      `json:"category" validate:"required"`
	ForwardData   ForwardData `json:"data" validate:"required"`
	TargetPubkeys []string    `json:"target_pubkeys" validate:"required"`
	Count         int64       `json:"count" validate:"required"`
}

type EncryptForwardNotification struct {
	Category      string   `json:"category" validate:"required"`
	ForwardData   string   `json:"data" validate:"required"`
	TargetPubkeys []string `json:"target_pubkeys" validate:"required"`
	EncryptKey    string   `json:"encrypt_key" validate:"required"`
	Count         int64    `json:"count" validate:"required"`
}

type ForwardData struct {
	SquareFeedMsg []ItemNotification `json:"squareFeed" validate:"required"`
}

// ItemNotification is a notification item
type ItemNotification struct {
	Type   string `json:"type"`   // "like", "reply", "post"
	PostID string `json:"postId"` // post ID

	// Like notification
	Like *LikeNotification `json:"like,omitempty"`

	// Comment notification
	Reply *ReplyNotification `json:"reply,omitempty"`

	// Post notification
	Post *PostNotification `json:"post,omitempty"`
}

// LikeNotification is the like notification
type LikeNotification struct {
	LikeID         string `json:"likeId"`
	AuthorPubkey   string `json:"authorPubkey"`
	IsSelfInvolved bool   `json:"isSelfInvolved"`
	PublishedAt    int64  `json:"publishedAt,omitempty"`
	DeletedAt      *int64 `json:"deletedAt,omitempty"`
}

// ReplyNotification is the comment notification
type ReplyNotification struct {
	ReplyID        string      `json:"replyId"`
	AuthorPubkey   string      `json:"authorPubkey"`
	Content        string      `json:"content"`
	ReplyToPubkey  string      `json:"replyToPubkey"`
	MediaList      []MediaItem `json:"mediaList"`
	IsSelfInvolved bool        `json:"isSelfInvolved"`
	PublishedAt    int64       `json:"publishedAt,omitempty"`
	DeletedAt      *int64      `json:"deletedAt,omitempty"`
}

// PostNotification is the post notification
type PostNotification struct {
	PostID       string            `json:"postId"`
	AuthorPubkey string            `json:"authorPubkey"`
	Content      string            `json:"content"`
	MediaList    []MediaItem       `json:"mediaList"`
	ArticleInfo  *gorm.ArticleInfo `json:"articleInfo"`
	PublishedAt  int64             `json:"publishedAt,omitempty"`
	DeletedAt    *int64            `json:"deletedAt,omitempty"`
}

// MediaItem is a media item
type MediaItem struct {
	Type    int         `json:"type"`
	Content interface{} `json:"content"`
}

// LikeItem is a like item
type LikeItem struct {
	LikeID       string `json:"likeId"`
	AuthorPubkey string `json:"authorPubkey"`
	PublishedAt  int64  `json:"publishedAt"`
}

// ReplyItem is a comment item
type ReplyItem struct {
	ReplyID       string      `json:"replyId"`
	AuthorPubkey  string      `json:"authorPubkey"`
	ReplyToPubkey string      `json:"replyToPubkey"`
	Content       string      `json:"content"`
	MediaList     []MediaItem `json:"mediaList"`
	PublishedAt   int64       `json:"publishedAt"`
}
