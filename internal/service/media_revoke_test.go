package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
)

const (
	revokeAuthor = "152d12040f14acf8ff1ca5780c81ef2e0205f25bace494f9376f8d0c88e42ebc"
	revokeOther  = "dc34663e507c67620f88e58383191f71594a6d608b005b9bf7e5e0a0e6abe679"
)

func v1URL(pubkey, hash string) string {
	return "https://files.example.com/api/v1/download/" + pubkey + "/sig/" + hash + ".jpg"
}

func TestParseV1DownloadURL(t *testing.T) {
	cases := []struct {
		raw  string
		want V1Key
		ok   bool
	}{
		{v1URL(revokeAuthor, "h1"), V1Key{revokeAuthor, "h1"}, true},
		{"https://x/api/v1/download/" + revokeAuthor + "/sig/h2", V1Key{revokeAuthor, "h2"}, true},
		{"https://x/image?url=" + "https%3A%2F%2Fy%2Fapi%2Fv1%2Fdownload%2F" + revokeAuthor + "%2Fsig%2Fh3.png", V1Key{revokeAuthor, "h3"}, true},
		{"https://x/api/v2/download/files/abc.jpg", V1Key{}, false},
		{"https://x/api/v1/download/info?fileHash=h", V1Key{}, false},
		{"https://x/api/v1/download/" + revokeAuthor + "/h4.jpg", V1Key{}, false},
		{"", V1Key{}, false},
	}

	for _, c := range cases {
		got, ok := ParseV1DownloadURL(c.raw)
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got %+v,%v want %+v,%v", c.raw, got, ok, c.want, c.ok)
		}
	}
}

// Only the author's own v1 links (including cover / thumbnail) are taken, deduplicated; someone else's pubkey and v2
// links are not.
func TestOwnV1Keys(t *testing.T) {
	list := modelGorm.MediaList{
		{Type: 1, URL: v1URL(revokeAuthor, "h1"), Thumbnail: v1URL(revokeAuthor, "h1")},
		{Type: 2, URL: v1URL(revokeAuthor, "v1"), Cover: v1URL(revokeAuthor, "c1")},
		{Type: 1, URL: v1URL(revokeOther, "h9")},
		{Type: 1, URL: "https://x/api/v2/download/files/k.jpg"},
	}

	got := OwnV1Keys(list, revokeAuthor)

	want := []V1Key{{revokeAuthor, "h1"}, {revokeAuthor, "v1"}, {revokeAuthor, "c1"}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %+v want %+v", got, want)
		}
	}
}

type fakeFinder struct {
	lists []modelGorm.MediaList
	err   error
	calls int
}

func (f *fakeFinder) FindAuthorMediaContaining(_ context.Context, _, _ string, _ []string) ([]modelGorm.MediaList, error) {
	f.calls++

	return f.lists, f.err
}

type recorded struct {
	mu     sync.Mutex
	bodies []revokeRequestBody
	tokens []string
	status int
}

func (r *recorded) handler(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var b revokeRequestBody

	_ = json.NewDecoder(req.Body).Decode(&b)
	r.bodies = append(r.bodies, b)
	r.tokens = append(r.tokens, req.Header.Get("X-Internal-Token"))

	if req.URL.Path != revokePath {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	if r.status != 0 {
		w.WriteHeader(r.status)

		return
	}

	w.WriteHeader(http.StatusOK)
}

func newTestRevoker(t *testing.T, cfg config.Revoke, finder mediaRefFinder) (*MediaRevoker, *recorded) {
	t.Helper()

	rec := &recorded{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	t.Cleanup(srv.Close)

	if cfg.Endpoint == "set" {
		cfg.Endpoint = srv.URL
	}

	return &MediaRevoker{cfg: cfg, finder: finder, client: &http.Client{Timeout: time.Second}, async: false}, rec
}

func deletedPost() *modelGorm.Post {
	return &modelGorm.Post{
		EventID:      "p1",
		AuthorPubkey: revokeAuthor,
		MediaList: modelGorm.MediaList{
			{Type: 1, URL: v1URL(revokeAuthor, "h1")},
			{Type: 1, URL: v1URL(revokeAuthor, "h2")},
			{Type: 1, URL: v1URL(revokeOther, "h3")},
		},
	}
}

// The author deletes a post: own files not referenced by other content are revoked; a file still referenced (h2) is
// not; someone else's file (h3) is not.
func TestOnPostDeletedRevokesOnlyUnreferencedOwnFiles(t *testing.T) {
	finder := &fakeFinder{lists: []modelGorm.MediaList{{{Type: 1, URL: v1URL(revokeAuthor, "h2")}}}}
	m, rec := newTestRevoker(t, config.Revoke{Enabled: true, Endpoint: "set", InternalToken: "test-token"}, finder)

	m.OnPostDeleted(context.Background(), deletedPost())

	if len(rec.bodies) != 1 {
		t.Fatalf("want 1 call, got %d", len(rec.bodies))
	}

	b := rec.bodies[0]
	if b.Action != revokeActionRevoke || len(b.Items) != 1 || b.Items[0] != (V1Key{revokeAuthor, "h1"}) {
		t.Fatalf("unexpected body %+v", b)
	}

	if rec.tokens[0] != "test-token" {
		t.Fatalf("token header missing")
	}
}

// All files are still referenced: no call.
func TestOnPostDeletedAllStillReferenced(t *testing.T) {
	finder := &fakeFinder{lists: []modelGorm.MediaList{{{URL: v1URL(revokeAuthor, "h1")}, {URL: v1URL(revokeAuthor, "h2")}}}}
	m, rec := newTestRevoker(t, config.Revoke{Enabled: true, Endpoint: "set"}, finder)

	m.OnPostDeleted(context.Background(), deletedPost())

	if len(rec.bodies) != 0 {
		t.Fatalf("want no call, got %+v", rec.bodies)
	}
}

// Reference lookup fails: nothing is revoked (better to miss a revocation).
func TestOnPostDeletedFinderErrorSkips(t *testing.T) {
	finder := &fakeFinder{err: errors.New("db down")}
	m, rec := newTestRevoker(t, config.Revoke{Enabled: true, Endpoint: "set"}, finder)

	m.OnPostDeleted(context.Background(), deletedPost())

	if len(rec.bodies) != 0 {
		t.Fatalf("want no call, got %+v", rec.bodies)
	}
}

// Switch off / no address configured: no reference lookup, no call.
func TestRevokerDisabledIsNoop(t *testing.T) {
	for _, cfg := range []config.Revoke{{Enabled: false, Endpoint: "set"}, {Enabled: true}} {
		finder := &fakeFinder{}
		m, rec := newTestRevoker(t, cfg, finder)

		m.OnPostDeleted(context.Background(), deletedPost())
		m.OnMediaPublished(context.Background(), revokeAuthor, deletedPost().MediaList)

		if finder.calls != 0 || len(rec.bodies) != 0 {
			t.Fatalf("cfg %+v: finder=%d calls=%d", cfg, finder.calls, len(rec.bodies))
		}
	}

	var nilRevoker *MediaRevoker

	nilRevoker.OnPostDeleted(context.Background(), deletedPost())
	nilRevoker.OnMediaPublished(context.Background(), revokeAuthor, nil)
}

// The download service returns an error: only logged, no panic.
func TestRevokeEndpointFailureOnlyLogs(t *testing.T) {
	m, rec := newTestRevoker(t, config.Revoke{Enabled: true, Endpoint: "set"}, &fakeFinder{})
	rec.status = http.StatusServiceUnavailable

	m.OnPostDeleted(context.Background(), deletedPost())

	if len(rec.bodies) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(rec.bodies))
	}

	// Unreachable address
	m.cfg.Endpoint = "http://127.0.0.1:1"
	m.OnPostDeleted(context.Background(), deletedPost())
}

// Publishing again: only the author's own v1 links are un-revoked.
func TestOnMediaPublishedUnrevokes(t *testing.T) {
	m, rec := newTestRevoker(t, config.Revoke{Enabled: true, Endpoint: "set"}, &fakeFinder{})

	m.OnMediaPublished(context.Background(), revokeAuthor, deletedPost().MediaList)

	if len(rec.bodies) != 1 || rec.bodies[0].Action != revokeActionUnrevoke || len(rec.bodies[0].Items) != 2 {
		t.Fatalf("unexpected %+v", rec.bodies)
	}

	// No own v1 link: no call
	m.OnMediaPublished(context.Background(), revokeAuthor, modelGorm.MediaList{{URL: v1URL(revokeOther, "x")}})

	if len(rec.bodies) != 1 {
		t.Fatalf("unexpected extra call")
	}
}
