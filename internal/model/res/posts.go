package res

// PostCreateData is the response data of a successful post
type PostCreateData struct {
	PostID       string       `json:"postId"`              // post ID
	AuthorPubkey string       `json:"authorPubkey"`        // public key of the post author
	Content      string       `json:"content"`             // text content
	ArticleInfo  *ArticleInfo `json:"articleInfo"`         // article information
	MediaList    []MediaItem  `json:"mediaList"`           // media list
	PublishedAt  int64        `json:"publishedAt"`         // publish time (13-digit timestamp)
	DeletedAt    *int64       `json:"deletedAt,omitempty"` // deletion time (13-digit timestamp, if deleted)
}

// InteractionCreateData is the response data of a successful interaction (consistent with the post response)
type InteractionCreateData struct {
	PostID        string      `json:"postId"`                  // post ID (root post ID of the interaction target)
	LikeId        string      `json:"likeId,omitempty"`        // like ID (returned when kind=3003)
	ReplyId       string      `json:"replyId,omitempty"`       // reply ID (returned when kind=3002)
	ReplyToPubkey string      `json:"replyToPubkey,omitempty"` // public key of the user replied to (returned when replying to a comment)
	AuthorPubkey  string      `json:"authorPubkey"`            // public key of the interacting user
	Content       string      `json:"content"`                 // interaction content
	MediaList     []MediaItem `json:"mediaList"`               // media list
	PublishedAt   int64       `json:"publishedAt"`             // interaction time (13-digit timestamp)
}

// EmptyData is empty response data (used for delete and similar operations)
type EmptyData struct{}

// DeletedPostData is the response data for re-posting after deletion
type DeletedPostData struct{}

// DeletedInteractionData is the response data for re-interacting after deletion
type DeletedInteractionData struct{}

// MediaItem is a media item - wraps the media information in the content field
type MediaItem struct {
	Type    int          `json:"type"`    // 1=image, 2=video, 3=audio
	Content MediaContent `json:"content"` // media content details
}

// MediaContent is the media content; it dynamically contains different fields depending on the type
type MediaContent struct {
	URL       string `json:"url"`                 // media URL (required)
	Width     *int64 `json:"width,omitempty"`     // width (image / video)
	Height    *int64 `json:"height,omitempty"`    // height (image / video)
	Duration  *int64 `json:"duration,omitempty"`  // duration (video / audio, milliseconds)
	Cover     string `json:"cover,omitempty"`     // cover (video)
	Thumbnail string `json:"thumbnail,omitempty"` // thumbnail URL
}

// PostDetailData is the post detail data (per the OpenAPI definition)
type PostDetailData struct {
	PostID        string       `json:"postId"`        // post ID
	AuthorPubkey  string       `json:"authorPubkey"`  // public key of the post author
	Content       string       `json:"content"`       // text content
	ArticleInfo   *ArticleInfo `json:"articleInfo"`   // article information
	RemindPubkeys []string     `json:"remindPubkeys"` // list of public keys to remind
	MediaList     []MediaItem  `json:"mediaList"`     // media list
	LikeList      []LikeItem   `json:"likeList"`      // like list
	LikesCount    int64        `json:"likesCount"`    // total number of likes
	ReplyList     []ReplyItem  `json:"replyList"`     // reply list
	RepliesCount  int64        `json:"repliesCount"`  // total number of replies
	PublishedAt   int64        `json:"publishedAt"`   // publish time (13-digit timestamp)
}

// LikeItem is a like item
type LikeItem struct {
	LikeID       string `json:"likeId"`       // like ID
	AuthorPubkey string `json:"authorPubkey"` // public key of the user who liked
	PublishedAt  int64  `json:"publishedAt"`  // like time
}

// ReplyItem is a reply item
type ReplyItem struct {
	ReplyID       string      `json:"replyId"`       // reply ID
	AuthorPubkey  string      `json:"authorPubkey"`  // public key of the replying user
	ReplyToPubkey string      `json:"replyToPubkey"` // public key of the user replied to
	Content       string      `json:"content"`       // reply content
	MediaList     []MediaItem `json:"mediaList"`     // media list
	PublishedAt   int64       `json:"publishedAt"`   // reply time
}

type SquareReplyItem struct {
	ReplyID       string            `json:"replyId"`       // reply ID
	AuthorPubkey  string            `json:"authorPubkey"`  // public key of the replying user
	ReplyToPubkey string            `json:"replyToPubkey"` // public key of the user replied to
	Content       string            `json:"content"`       // reply content
	MediaList     []SquareMediaItem `json:"mediaList"`     // media list
	PublishedAt   int64             `json:"publishedAt"`   // reply time
}

// SquarePost is a single post in the square feed
type SquarePost struct {
	PostID       string            `json:"postId"`       // unique post ID
	AuthorPubkey string            `json:"authorPubkey"` // public key of the post author
	Content      string            `json:"content"`      // text content
	ArticleInfo  *ArticleInfo      `json:"articleInfo"`  // article information
	MediaList    []SquareMediaItem `json:"mediaList"`    // post images (empty array if none)
	LikeList     []LikeItem        `json:"likeList"`     // list of users who liked (newest first)
	LikesCount   int64             `json:"likesCount"`   // total number of likes
	ReplyList    []SquareReplyItem `json:"replyList"`    // list of reply posts
	RepliesCount int64             `json:"repliesCount"` // total number of replies
	PublishedAt  int64             `json:"publishedAt"`  // post creation timestamp, 13 digits, in milliseconds
}

// PrivacySetting is a configuration item
type PrivacySetting struct {
	Pubkey                  string `json:"pubkey"`
	DefaultFriendsViewScope int    `json:"defaultFriendsViewScopeDays"`
	StrangersCanViewLastTen bool   `json:"strangersCanViewLastTen"`
	MomentsBackgroundUrl    string `json:"momentsBackgroundUrl"`
}

// SquareFeedPage is the paginated result of the square feed
type SquareFeedPage struct {
	MomentsUserSetting *PrivacySetting `json:"momentsUserSetting"` // the user's own Moments profile page settings
	PostList           []SquarePost    `json:"postList"`           // post list of this page (in descending creation time)
}

// SquareFeedResponse is the successful response of the Moments square
type SquareFeedResponse struct {
	Code int32           `json:"code"` // business status code, 0 means success
	Msg  string          `json:"msg"`  // business message
	Data *SquareFeedPage `json:"data"` // response data
}

// SquareMediaItem is a media item
type SquareMediaItem struct {
	Type    int         `json:"type"` // 1=image, 2=video, 3=audio
	Content interface{} `json:"content"`
}

type ImageData struct {
	URL       string `json:"url"`
	Width     int64  `json:"width"`               // width
	Height    int64  `json:"height"`              // height
	Thumbnail string `json:"thumbnail,omitempty"` // thumbnail URL
}

type VideoData struct {
	URL       string `json:"url"`
	Width     int64  `json:"width"`               // width
	Height    int64  `json:"height"`              // height
	Duration  int64  `json:"duration"`            // duration (ms)
	Cover     string `json:"cover"`               // video cover URL
	Thumbnail string `json:"thumbnail,omitempty"` // thumbnail URL
}

type AudioData struct {
	URL      string `json:"url"`
	Duration int64  `json:"duration,omitempty"`
}

// MomentsPreview is the Moments preview data
type MomentsPreview struct {
	MediaList []MediaItem `json:"mediaList"` // preview media list (at most 4 images / videos)
}

// PostInteractionsPaginatedData is the response of the paginated post interaction data
type PostInteractionsPaginatedData struct {
	PostID     string            `json:"postId"`              // post ID
	Items      []InteractionItem `json:"items,omitempty"`     // interaction item list (generic format)
	LikeList   []LikeItem        `json:"likeList,omitempty"`  // like list (used when type=like)
	ReplyList  []ReplyItem       `json:"replyList,omitempty"` // reply list (used when type=comment)
	HasMore    bool              `json:"hasMore"`             // whether there is more data
	NextCursor string            `json:"nextCursor"`          // cursor of the next page
}

// InteractionItem is an interaction item
type InteractionItem struct {
	EventID       string      `json:"eventId"`                 // interaction event ID
	Type          int         `json:"type"`                    // interaction type 1=like 2=comment
	AuthorPubkey  string      `json:"authorPubkey"`            // public key of the interacting user
	Content       string      `json:"content,omitempty"`       // comment content (comment type only)
	MediaList     []MediaItem `json:"mediaList,omitempty"`     // media list (comment type only)
	ReplyToPubkey string      `json:"replyToPubkey,omitempty"` // public key of the user replied to (comment replies only)
	InteractedAt  int64       `json:"interactedAt"`            // interaction time (13-digit timestamp)
}

// RootPostInfo is the root post information
type RootPostInfo struct {
	PostID        string      `json:"postId"`        // post ID
	AuthorPubkey  string      `json:"authorPubkey"`  // author public key
	Content       string      `json:"content"`       // post content
	RemindPubkeys []string    `json:"remindPubkeys"` // list of public keys of the reminded users
	MediaList     []MediaItem `json:"mediaList"`     // media list
	PublishedAt   int64       `json:"publishedAt"`   // like time (13-digit timestamp)
}

// LikePost is the like information
type LikePost struct {
	LikeID       string `json:"likeId"`              // like ID
	AuthorPubkey string `json:"authorPubkey"`        // public key of the user who liked
	PublishedAt  int64  `json:"publishedAt"`         // like time (13-digit timestamp)
	DeletedAt    *int64 `json:"deletedAt,omitempty"` // deletion time (13-digit timestamp, optional)
}

// ReplyPost is the reply post information
type ReplyPost struct {
	ReplyID       string      `json:"replyId"`             // reply post ID
	AuthorPubkey  string      `json:"authorPubkey"`        // public key of the replying user
	ReplyToPubkey string      `json:"replyToPubkey"`       // author of the post replied to
	Content       string      `json:"content"`             // reply text content
	MediaList     []MediaItem `json:"mediaList"`           // media list in the reply
	PublishedAt   int64       `json:"publishedAt"`         // publish time (13-digit timestamp)
	DeletedAt     *int64      `json:"deletedAt,omitempty"` // deletion time (13-digit timestamp, optional)
}

// ArticleInfo is the article information
type ArticleInfo struct {
	Title     string `json:"title,omitempty"`
	Picture   string `json:"picture,omitempty"`
	Name      string `json:"name,omitempty"`
	ArticleId string `json:"articleId,omitempty"`
	AccountId string `json:"accountId,omitempty"`
}
