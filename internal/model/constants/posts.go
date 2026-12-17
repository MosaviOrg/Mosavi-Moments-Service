package constants

import "strings"

// Event type constants
const (
	EventKindPost    = 3001 // post
	EventKindComment = 3002 // comment
	EventKindLike    = 3003 // like
	EventKindDelete  = 5    // delete
)

// Media type constants
const (
	MediaTypeImage = 1 // image
	MediaTypeVideo = 2 // video
	MediaTypeAudio = 3 // audio
)

// VisibilityScopePublic is the only per-post visibility scope that is accepted (per-post visibility is not supported)
const VisibilityScopePublic = "public"

// Interaction type constants
const (
	InteractionTypeLike     = "like"     // like
	InteractionTypeComment  = "comment"  // comment
	InteractionTypeShare    = "share"    // share
	InteractionTypeBookmark = "bookmark" // bookmark
	InteractionTypeDelete   = "delete"   // delete
)

// Field length limit constants
const (
	PubkeyLength            = 64   // public key length
	EventIDLength           = 64   // event ID length
	SignatureLength         = 128  // signature length
	MaxContentLength        = 4001 // maximum content length
	MaxCommentContentLength = 1501 // maximum comment content length
	MaxMediaItems           = 9    // maximum number of media items
)

// Time-related constants
const (
	MaxFutureTimeDiff = 300        // maximum time difference into the future (5 minutes)
	MaxPastTimeDiff   = 86400 * 30 // maximum time difference into the past (30 days)
)

// Duration conversion constants
const (
	SecondsToMilliseconds = 1000 // multiplier from seconds to milliseconds
)

// Default value constants
const (
	DefaultVisibilityScope = VisibilityScopePublic // the stored visibility of every post
)

// Pagination-related constants
const (
	DirectionForward = "forward" // page up: relative to the cursor, fetch posts newer than the cursor
	DirectionNext    = "next"    // page down: relative to the cursor, fetch posts older than the cursor
)

// Database-operation-related constants
const (
	DefaultInteractionLimit = 100 // default interaction query limit
)

// Validation helper functions
func IsValidEventKind(kind int) bool {
	return kind == EventKindPost || kind == EventKindComment || kind == EventKindLike || kind == EventKindDelete
}

func IsValidPostEventKind(kind int) bool {
	return kind == EventKindPost
}

func IsValidInteractionEventKind(kind int) bool {
	return kind == EventKindComment || kind == EventKindLike || kind == EventKindDelete
}

func IsValidMediaType(mediaType int) bool {
	return mediaType == MediaTypeImage || mediaType == MediaTypeVideo || mediaType == MediaTypeAudio
}

func IsValidInteractionType(interactionType string) bool {
	return interactionType == InteractionTypeLike || interactionType == InteractionTypeComment ||
		interactionType == InteractionTypeShare || interactionType == InteractionTypeBookmark ||
		interactionType == InteractionTypeDelete
}

// HasValidContent checks whether there is valid content (text content or a media list)
func HasValidContent(content string, mediaListCount int) bool {
	hasContent := len(strings.TrimSpace(content)) > 0
	hasMediaList := mediaListCount > 0
	return hasContent || hasMediaList
} // GetValidInteractionTypes returns all valid interaction types
func GetValidInteractionTypes() []string {
	return []string{
		InteractionTypeLike,
		InteractionTypeComment,
		InteractionTypeShare,
		InteractionTypeBookmark,
		InteractionTypeDelete,
	}
}

// GetValidMediaTypes returns all valid media types
func GetValidMediaTypes() []int {
	return []int{
		MediaTypeImage,
		MediaTypeVideo,
		MediaTypeAudio,
	}
}

// GetValidEventKinds returns all valid event kinds
func GetValidEventKinds() []int {
	return []int{
		EventKindPost,
		EventKindComment,
		EventKindLike,
		EventKindDelete,
	}
}
