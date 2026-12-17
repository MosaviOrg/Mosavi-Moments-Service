package req

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
)

// NostrEvent is the Nostr event structure
type NostrEvent struct {
	Kind      int        `json:"kind" binding:"required"`       // 3001=post, 3002=comment, 3003=like, 5=delete
	ID        string     `json:"id" binding:"required"`         // event ID
	Pubkey    string     `json:"pubkey" binding:"required"`     // publisher public key
	CreatedAt int64      `json:"created_at" binding:"required"` // Unix timestamp
	Content   string     `json:"content"`                       // content
	Sig       string     `json:"sig" binding:"required"`        // signature
	Tags      [][]string `json:"tags"`                          // tag array
}

// Visibility is the shape of the per-post visibility field. Per-post visibility is not supported: only an empty value or
// scope "public" without pubkey lists is accepted (see ValidateVisibility); the account-level privacy settings (friends see
// the last N days, strangers the last ten posts) are the supported controls.
type Visibility struct {
	Scope          string   `json:"scope"`                    // only "public" (or empty) is accepted
	IncludePubkeys []string `json:"includePubkeys,omitempty"` // must be empty
	ExcludePubkeys []string `json:"excludePubkeys,omitempty"` // must be empty
}

// ErrVisibilityNotSupported is returned for any per-post visibility other than an empty value or scope "public".
var ErrVisibilityNotSupported = errors.New(`per-post visibility is not supported: send no visibility, null, [], {} or {"scope":"public"} without pubkey lists`)

// PostEventSubmit is the post request
type PostEventSubmit struct {
	Event         NostrEvent      `json:"event" binding:"required"`
	RemindPubkeys []string        `json:"remindPubkeys,omitempty"` // list of public keys to remind (optional)
	Visibility    json.RawMessage `json:"visibility,omitempty"`    // optional; only an empty value or scope "public" (see ValidateVisibility)
}

// InteractionEventSubmit is the interaction request (like, comment, etc.)
type InteractionEventSubmit struct {
	Event NostrEvent `json:"event" binding:"required"`
}

// DeletePostSubmit is the delete post request
type DeletePostSubmit struct {
	Event  NostrEvent `json:"event" binding:"required"` // delete event
	PostID string     `json:"-"`                        // target post ID (used for validation, taken from the path parameter)
}

// PostContent is the post content structure (used to parse event.content)
type PostContent struct {
	Content     string          `json:"content"`     // text content
	MediaList   []MediaItem     `json:"mediaList"`   // media list
	ArticleInfo json.RawMessage `json:"articleInfo"` // article link
}

// MediaContent is a custom media content type that supports both string and JSON object formats
type MediaContent string

// UnmarshalJSON is the custom JSON parsing that supports both string and object formats
func (mc *MediaContent) UnmarshalJSON(data []byte) error {
	// Try to parse as a string
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		*mc = MediaContent(str)
		return nil
	}

	// If parsing as a string fails, it is a JSON object, so save the raw JSON directly
	*mc = MediaContent(string(data))
	return nil
}

// String returns the string representation
func (mc MediaContent) String() string {
	return string(mc)
}

// MediaItem is a media item
type MediaItem struct {
	Type    int          `json:"type" binding:"required,oneof=1 2 3"` // 1=image, 2=video, 3=audio
	Content MediaContent `json:"content" binding:"required"`          // media content, either a URL string or a JSON object
}

// Validate validates the post request
func (req *PostEventSubmit) Validate() error {
	// 1. Basic field validation
	if err := req.validateEventBasicFields(constants.EventKindPost); err != nil {
		return err
	}

	// 2. Content format validation (mandatory, including empty content)
	if err := req.validateContentFormat(); err != nil {
		return err
	}

	// 3. Remind pubkey validation
	if err := req.validateRemindPubkeys(); err != nil {
		return err
	}

	// 4. Visibility: only an empty value or scope public
	return req.ValidateVisibility()
}

// validateEventBasicFields validates the basic event fields
func (req *PostEventSubmit) validateEventBasicFields(expectedKind int) error {
	event := &req.Event

	// Validate the event kind
	if event.Kind != expectedKind {
		return fmt.Errorf("invalid event kind for post, expected %d", expectedKind)
	}

	// Validate field lengths
	if len(event.Pubkey) != constants.PubkeyLength {
		return fmt.Errorf("invalid pubkey format, expected %d hex characters", constants.PubkeyLength)
	}
	if len(event.ID) != constants.EventIDLength {
		return fmt.Errorf("invalid event id format, expected %d hex characters", constants.EventIDLength)
	}
	if len(event.Sig) != constants.SignatureLength {
		return fmt.Errorf("invalid signature format, expected %d hex characters", constants.SignatureLength)
	}

	return nil
}

// validateContentFormat validates the content format
func (req *PostEventSubmit) validateContentFormat() error {
	if req.Event.Content == "" {
		return errors.New("invalid content format")
	}

	var postContent PostContent
	if err := json.Unmarshal([]byte(req.Event.Content), &postContent); err != nil {
		return fmt.Errorf("invalid content format: %v", err)
	}

	// Validate that at least one of content and mediaList is present
	hasContent := len(strings.TrimSpace(postContent.Content)) > 0
	hasMediaList := len(postContent.MediaList) > 0
	hasArticleInfo := len(postContent.ArticleInfo) > 0

	if !hasContent && !hasMediaList && !hasArticleInfo {
		return errors.New("content or mediaList or articleInfo must have at least one")
	}

	// Article information: client rendering requires all fields. If it is provided but a field is missing (not all empty), reject it directly
	if hasArticleInfo {
		var articleInfo gorm.ArticleInfo
		if err := json.Unmarshal(postContent.ArticleInfo, &articleInfo); err != nil {
			return fmt.Errorf("invalid content format: invalid articleInfo: %v", err)
		}
		if !articleInfo.IsEmpty() && !articleInfo.IsComplete() {
			return errors.New("incomplete articleInfo, all fields are required")
		}
	}

	// Count the actual characters (not bytes)
	contentCharCount := utf8.RuneCountInString(postContent.Content)
	log.Debugf("content length: characters=%d, bytes=%d", contentCharCount, len(postContent.Content))

	// Validate the number of content characters (limit 5000 characters)
	if contentCharCount > constants.MaxContentLength {
		return fmt.Errorf("content too long, maximum %d characters", constants.MaxContentLength)
	}

	// Validate the media list
	if len(postContent.MediaList) > constants.MaxMediaItems {
		return fmt.Errorf("too many media items, maximum %d allowed", constants.MaxMediaItems)
	}

	for _, media := range postContent.MediaList {
		if media.Type == 0 || media.Content == "" {
			return errors.New("invalid media item")
		}
		if !constants.IsValidMediaType(media.Type) {
			return fmt.Errorf("unsupported media type: %d", media.Type)
		}
	}

	return nil
}

// InteractionEventSubmit validates the content format
func (req *InteractionEventSubmit) validateContentFormat() error {

	if req.Event.Kind != constants.EventKindComment {
		return nil // likes and deletes need no content validation
	}

	if req.Event.Content == "" {
		return errors.New("invalid content format")
	}

	var postContent PostContent
	if err := json.Unmarshal([]byte(req.Event.Content), &postContent); err != nil {
		return fmt.Errorf("invalid content format: %v", err)
	}

	// Validate that at least one of content and mediaList is present
	hasContent := len(strings.TrimSpace(postContent.Content)) > 0
	hasMediaList := len(postContent.MediaList) > 0

	if !hasContent && !hasMediaList {
		return errors.New("content or mediaList must have at least one")
	}

	// Count the actual characters (not bytes)
	contentCharCount := utf8.RuneCountInString(postContent.Content)
	log.Debugf("content length: characters=%d, bytes=%d", contentCharCount, len(postContent.Content))

	// Validate the number of content characters (limit 1500 characters)
	if contentCharCount > constants.MaxCommentContentLength {
		return fmt.Errorf("content too long, maximum %d characters", constants.MaxCommentContentLength)
	}

	// Validate the media list
	if len(postContent.MediaList) > constants.MaxMediaItems {
		return fmt.Errorf("too many media items, maximum %d allowed", constants.MaxMediaItems)
	}

	for _, media := range postContent.MediaList {
		if media.Type == 0 || media.Content == "" {
			return errors.New("invalid media item")
		}
		if !constants.IsValidMediaType(media.Type) {
			return fmt.Errorf("unsupported media type: %d", media.Type)
		}
	}

	return nil
}

// validateRemindPubkeys validates the remind public keys
func (req *PostEventSubmit) validateRemindPubkeys() error {
	for _, pubkey := range req.RemindPubkeys {
		if len(pubkey) != constants.PubkeyLength {
			return fmt.Errorf("invalid remind pubkey format, expected %d hex characters", constants.PubkeyLength)
		}
	}
	return nil
}

// ValidateVisibility accepts only a visibility that restricts nothing: missing, null, an empty array, an empty object, or
// {"scope":"public"} (scope may also be empty) without include / exclude pubkeys and without other fields. Anything else
// returns ErrVisibilityNotSupported, before the post is stored or published.
func (req *PostEventSubmit) ValidateVisibility() error {
	raw := bytes.TrimSpace(req.Visibility)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}

	switch raw[0] {
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err == nil && len(items) == 0 {
			return nil
		}
	case '{':
		var visibility Visibility

		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()

		if err := dec.Decode(&visibility); err == nil &&
			(visibility.Scope == "" || visibility.Scope == constants.VisibilityScopePublic) &&
			len(visibility.IncludePubkeys) == 0 && len(visibility.ExcludePubkeys) == 0 {
			return nil
		}
	}

	return ErrVisibilityNotSupported
}

// ValidateInteractionRequest validates the interaction request
func (req *InteractionEventSubmit) Validate() error {
	// Validate the event kind - the interaction endpoint accepts 3002 (comment), 3003 (like) and 5 (delete)
	if !constants.IsValidInteractionEventKind(req.Event.Kind) {
		return fmt.Errorf("invalid event kind for interaction, expected %d(comment), %d(like), or %d(delete)",
			constants.EventKindComment, constants.EventKindLike, constants.EventKindDelete)
	}

	// 2. Content format validation (mandatory, including empty content)
	if err := req.validateContentFormat(); err != nil {
		return err
	}

	// Validate the public key format (64-character hex)
	if len(req.Event.Pubkey) != constants.PubkeyLength {
		return fmt.Errorf("invalid pubkey format, expected %d hex characters", constants.PubkeyLength)
	}

	// Validate the event ID format (64-character hex)
	if len(req.Event.ID) != constants.EventIDLength {
		return fmt.Errorf("invalid event id format, expected %d hex characters", constants.EventIDLength)
	}

	// Validate the signature format (128-character hex)
	if len(req.Event.Sig) != constants.SignatureLength {
		return fmt.Errorf("invalid signature format, expected %d hex characters", constants.SignatureLength)
	}

	return nil
}

// Validate validates the delete post request
func (req *DeletePostSubmit) Validate() error {
	// 1. Validate the PostID format
	if len(req.PostID) != constants.EventIDLength {
		return fmt.Errorf("invalid post id format, expected %d hex characters", constants.EventIDLength)
	}

	// 2. Validate the basic fields of the delete event
	return req.validateEventBasicFields(constants.EventKindDelete)
}

// validateEventBasicFields validates the basic event fields
func (req *DeletePostSubmit) validateEventBasicFields(expectedKind int) error {
	event := &req.Event

	// Validate the event kind
	if event.Kind != expectedKind {
		return fmt.Errorf("invalid event kind for delete, expected %d", expectedKind)
	}

	// Validate whether the basic fields are empty
	if event.ID == "" || event.Pubkey == "" || event.Sig == "" {
		return errors.New("missing required fields: id, pubkey, or sig")
	}

	// Validate field lengths
	if len(event.Pubkey) != constants.PubkeyLength {
		return fmt.Errorf("invalid pubkey format, expected %d hex characters", constants.PubkeyLength)
	}
	if len(event.ID) != constants.EventIDLength {
		return fmt.Errorf("invalid event id format, expected %d hex characters", constants.EventIDLength)
	}
	if len(event.Sig) != constants.SignatureLength {
		return fmt.Errorf("invalid signature format, expected %d hex characters", constants.SignatureLength)
	}

	return nil
}
