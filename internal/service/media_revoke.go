package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
)

// Revoking v1 download links.
//
// After a post is deleted, for the v1 links in its media_list whose pubkey is the author's own
// (/api/v1/download/<pubkey>/<secret>/<hash>), if no other non-deleted post / comment of the author still references
// the same (pubkey, hash), the download service's internal route is called to register the revocation.
// When the author later publishes a post / comment that references the same file again, the revocation is lifted.
// The same file uploaded by someone else has a different pubkey and is not affected. A failed call is only logged and
// does not affect the delete / publish itself.
// With [Revoke] Enabled=false (the default) nothing is done.

const (
	v1DownloadPathPrefix = "/api/v1/download/"
	revokePath           = "/api/v2/internal/revoke"
	revokeDefaultTimeout = 3 * time.Second
	revokeMaxItems       = 100
	revokeActionRevoke   = "revoke"
	revokeActionUnrevoke = "unrevoke"
)

var errRevokeHTTPStatus = errors.New("revoke endpoint returned non-200")

// V1Key is the (pubkey, hash) of one v1 link. The JSON field names match the download service's revoke API.
type V1Key struct {
	Pubkey   string `json:"pubkey"`
	FileHash string `json:"fileHash"` //nolint:tagliatelle // matches the download service API
}

// ParseV1DownloadURL extracts the pubkey and hash (without extension, as the download service does) of a v1 link from
// a media URL. A v1 link wrapped in a query parameter (such as a media proxy's ?url=...) is also recognised.
// ok=false when it is not a v1 link.
func ParseV1DownloadURL(raw string) (V1Key, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return V1Key{}, false
	}

	u, err := url.Parse(raw)
	if err != nil {
		return V1Key{}, false
	}

	if k, ok := parseV1Path(u.Path); ok {
		return k, true
	}

	for _, vals := range u.Query() {
		for _, v := range vals {
			if !strings.Contains(v, v1DownloadPathPrefix) {
				continue
			}

			inner, perr := url.Parse(v)
			if perr != nil {
				continue
			}

			if k, ok := parseV1Path(inner.Path); ok {
				return k, true
			}
		}
	}

	return V1Key{}, false
}

func parseV1Path(p string) (V1Key, bool) {
	_, rest, found := strings.Cut(p, v1DownloadPathPrefix)
	if !found {
		return V1Key{}, false
	}

	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return V1Key{}, false
	}

	hash := strings.TrimSuffix(parts[2], path.Ext(parts[2]))
	if hash == "" {
		return V1Key{}, false
	}

	return V1Key{Pubkey: parts[0], FileHash: hash}, true
}

// OwnV1Keys returns the deduplicated v1 links in media_list (URL / cover / thumbnail) whose pubkey is author.
func OwnV1Keys(list modelGorm.MediaList, author string) []V1Key {
	seen := map[V1Key]bool{}

	var keys []V1Key

	for _, m := range list {
		for _, raw := range []string{m.URL, m.Cover, m.Thumbnail} {
			k, ok := ParseV1DownloadURL(raw)
			if !ok || !strings.EqualFold(k.Pubkey, author) || seen[k] {
				continue
			}

			seen[k] = true
			keys = append(keys, k)
		}
	}

	return keys
}

// mediaRefFinder looks up the media of the author's other non-deleted content (implemented by PostsRepo; replaced in
// tests).
type mediaRefFinder interface {
	FindAuthorMediaContaining(ctx context.Context, authorPubkey, excludePostID string, needles []string) ([]modelGorm.MediaList, error)
}

// MediaRevoker calls the download service to register / lift revocations.
type MediaRevoker struct {
	cfg    config.Revoke
	finder mediaRefFinder
	client *http.Client
	// async=true runs the work in the background (does not slow down the delete / publish response); false in tests.
	async bool
}

func NewMediaRevoker(env config.Env, postsRepo *repo.PostsRepo) *MediaRevoker {
	timeout := revokeDefaultTimeout
	if env.Revoke.TimeoutMs > 0 {
		timeout = time.Duration(env.Revoke.TimeoutMs) * time.Millisecond
	}

	log.Infof("[revoke] enabled=%v, endpoint set=%v, token set=%v",
		env.Revoke.Enabled, env.Revoke.Endpoint != "", env.Revoke.InternalToken != "")

	return &MediaRevoker{
		cfg:    env.Revoke,
		finder: postsRepo,
		client: &http.Client{Timeout: timeout},
		async:  true,
	}
}

// Active reports whether the switch is on and a download service address is configured.
func (m *MediaRevoker) Active() bool {
	return m != nil && m.cfg.Enabled && m.cfg.Endpoint != ""
}

// OnPostDeleted is called after a post has been deleted. post is the post as read before the delete; only its
// media_list and author are used. The background work does not inherit ctx's cancellation (it finishes after the
// request ends) and has its own timeout.
func (m *MediaRevoker) OnPostDeleted(ctx context.Context, post *modelGorm.Post) {
	if !m.Active() || post == nil {
		return
	}

	keys := OwnV1Keys(post.MediaList, post.AuthorPubkey)
	if len(keys) == 0 {
		return
	}

	m.run(ctx, func(ctx context.Context) {
		m.revokeUnreferenced(ctx, post.EventID, post.AuthorPubkey, keys)
	})
}

// OnMediaPublished is called after the author has published a post / comment: any of the author's own v1 links in it
// that were revoked earlier are un-revoked.
func (m *MediaRevoker) OnMediaPublished(ctx context.Context, author string, list modelGorm.MediaList) {
	if !m.Active() {
		return
	}

	keys := OwnV1Keys(list, author)
	if len(keys) == 0 {
		return
	}

	m.run(ctx, func(ctx context.Context) {
		err := m.call(ctx, revokeActionUnrevoke, keys)
		if err != nil {
			log.Errorf("[revoke] unrevoke %d key(s) for author %s failed: %v", len(keys), logmask.Pubkey(author), err)
		}
	})
}

func (m *MediaRevoker) run(parent context.Context, f func(ctx context.Context)) {
	bind := log.CaptureTrace() // the background lines carry the trace id of the request that started them
	exec := func() {
		defer bind()()
		defer func() {
			if r := recover(); r != nil {
				log.RecoveredPanic("media revoke", r)
			}
		}()

		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 4*m.client.Timeout)
		defer cancel()

		f(ctx)
	}

	if m.async {
		go exec()

		return
	}

	exec()
}

// revokeUnreferenced registers the revocation of the keys that are not referenced by any other non-deleted content of
// the author. If the reference lookup fails nothing is revoked (better to miss a revocation than to break a file that
// is still in use).
func (m *MediaRevoker) revokeUnreferenced(ctx context.Context, postID, author string, keys []V1Key) {
	needles := make([]string, 0, len(keys))
	for _, k := range keys {
		needles = append(needles, k.FileHash)
	}

	lists, err := m.finder.FindAuthorMediaContaining(ctx, author, postID, needles)
	if err != nil {
		log.Errorf("[revoke] post %s: reference check failed, skip revoke: %v", postID, err)

		return
	}

	inUse := map[V1Key]bool{}

	for _, l := range lists {
		for _, k := range OwnV1Keys(l, author) {
			inUse[k] = true
		}
	}

	targets := make([]V1Key, 0, len(keys))

	for _, k := range keys {
		if !inUse[k] {
			targets = append(targets, k)
		}
	}

	if len(targets) == 0 {
		log.Infof("[revoke] post %s: all %d key(s) still referenced, nothing to revoke", postID, len(keys))

		return
	}

	err = m.call(ctx, revokeActionRevoke, targets)
	if err != nil {
		log.Errorf("[revoke] post %s: revoke %d key(s) failed: %v", postID, len(targets), err)

		return
	}

	log.Infof("[revoke] post %s: revoked %d key(s), %d still referenced", postID, len(targets), len(keys)-len(targets))
}

type revokeRequestBody struct {
	Action string  `json:"action"`
	Items  []V1Key `json:"items"`
}

func (m *MediaRevoker) call(ctx context.Context, action string, keys []V1Key) error {
	for start := 0; start < len(keys); start += revokeMaxItems {
		end := min(start+revokeMaxItems, len(keys))

		body, err := json.Marshal(revokeRequestBody{Action: action, Items: keys[start:end]})
		if err != nil {
			return fmt.Errorf("marshal: %w", err)
		}

		endpoint := strings.TrimRight(m.cfg.Endpoint, "/") + revokePath

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("new request: %w", err)
		}

		req.Header.Set("Content-Type", "application/json")

		if m.cfg.InternalToken != "" {
			req.Header.Set("X-Internal-Token", m.cfg.InternalToken)
		}

		resp, err := m.client.Do(req)
		if err != nil {
			return fmt.Errorf("post: %w", err)
		}

		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%w: %d", errRevokeHTTPStatus, resp.StatusCode)
		}
	}

	return nil
}
