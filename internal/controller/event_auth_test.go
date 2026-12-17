package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/gin-gonic/gin"
	"github.com/nbd-wtf/go-nostr"
)

// These cases take the debug plaintext branch (ek is empty and Env=debug); the check runs before the service is called,
// so a nil service is never reached; if the check were bypassed, the nil service would panic and the case would fail as well.

func signEvt(t *testing.T, sk string, kind int, content string, tags nostr.Tags) map[string]any {
	t.Helper()

	evt := nostr.Event{CreatedAt: nostr.Now(), Kind: kind, Tags: tags, Content: content}

	err := evt.Sign(sk)
	if err != nil {
		t.Fatal(err)
	}

	tagsOut := make([][]string, 0, len(tags))
	for _, tg := range tags {
		tagsOut = append(tagsOut, []string(tg))
	}

	return map[string]any{
		"kind": evt.Kind, "id": evt.ID, "pubkey": evt.PubKey, "created_at": int64(evt.CreatedAt),
		"content": evt.Content, "sig": evt.Sig, "tags": tagsOut,
	}
}

func keypair(t *testing.T) (string, string) {
	t.Helper()

	sk := nostr.GeneratePrivateKey()

	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		t.Fatal(err)
	}

	return sk, pk
}

func doJSON(t *testing.T, h gin.HandlerFunc, route, path, headerPubkey string, body any) int {
	t.Helper()
	gin.SetMode(gin.TestMode)

	prev := config.EnvConfig.Basic.Env
	config.EnvConfig.Basic.Env = "debug"

	t.Cleanup(func() { config.EnvConfig.Basic.Env = prev })

	r := gin.New()
	r.POST(route, h)

	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Pubkey", headerPubkey)
	req.Header.Set("User-Agent", "Version/1.9.5 Build/1 OS/ios Language/ja")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var resp struct {
		Code int `json:"code"`
	}

	err = json.Unmarshal(w.Body.Bytes(), &resp)
	if err != nil {
		t.Fatalf("bad response %q: %v", w.Body.String(), err)
	}

	return resp.Code
}

func TestCreatePost_RejectsImpersonation(t *testing.T) {
	victimSK, _ := keypair(t)
	_, attackerPK := keypair(t)
	c := &PostsController{}
	body := map[string]any{"event": signEvt(t, victimSK, 3001, `{"content":"fake","mediaList":[]}`, nil)}

	code := doJSON(t, c.CreatePost, "/posts", "/posts", attackerPK, body)
	if code != xerror.ErrInteractionsUnauthorized.Code {
		t.Fatalf("code=%d, want %d", code, xerror.ErrInteractionsUnauthorized.Code)
	}
}

func TestCreatePost_RejectsTamperedContent(t *testing.T) {
	sk, pk := keypair(t)
	c := &PostsController{}
	ev := signEvt(t, sk, 3001, `{"content":"original","mediaList":[]}`, nil)
	ev["content"] = `{"content":"tampered","mediaList":[]}`

	code := doJSON(t, c.CreatePost, "/posts", "/posts", pk, map[string]any{"event": ev})
	if code != xerror.ErrPostsInvalidSignatureFormat.Code {
		t.Fatalf("code=%d, want %d", code, xerror.ErrPostsInvalidSignatureFormat.Code)
	}
}

func TestCreateInteraction_RejectsImpersonatedLike(t *testing.T) {
	victimSK, _ := keypair(t)
	_, attackerPK := keypair(t)
	c := &InteractionsController{}
	postID := strings.Repeat("a", 64)
	ev := signEvt(t, victimSK, 3003, "", nostr.Tags{{"e", postID, "root"}})

	code := doJSON(t, c.CreateInteraction, "/i/:postId", "/i/"+postID, attackerPK, map[string]any{"event": ev})
	if code != xerror.ErrInteractionsUnauthorized.Code {
		t.Fatalf("code=%d, want %d", code, xerror.ErrInteractionsUnauthorized.Code)
	}
}

func TestCreateInteraction_RejectsForgedReplySignature(t *testing.T) {
	_, victimPK := keypair(t)
	attackerSK, _ := keypair(t)
	c := &InteractionsController{}
	postID := strings.Repeat("a", 64)
	replyID := strings.Repeat("b", 64)
	tags := nostr.Tags{{"e", postID, "root"}, {"e", replyID, "reply"}}
	ev := signEvt(t, attackerSK, 3002, `{"content":"fake","mediaList":[]}`, tags)
	// Both the header and the body carry the victim's pubkey (simulating a gateway bypass), the id is recomputed for the victim, and the signature is still the attacker's
	ev["pubkey"] = victimPK
	createdAt, okTS := ev["created_at"].(int64)
	content, okContent := ev["content"].(string)

	if !okTS || !okContent {
		t.Fatalf("unexpected event field types: %T %T", ev["created_at"], ev["content"])
	}

	re := nostr.Event{PubKey: victimPK, CreatedAt: nostr.Timestamp(createdAt), Kind: 3002, Tags: tags, Content: content}
	ev["id"] = re.GetID()

	code := doJSON(t, c.CreateInteraction, "/i/:postId/:replyId", "/i/"+postID+"/"+replyID, victimPK, map[string]any{"event": ev})
	if code != xerror.ErrInteractionsInvalidSignatureFormat.Code {
		t.Fatalf("code=%d, want %d", code, xerror.ErrInteractionsInvalidSignatureFormat.Code)
	}
}

// Per-post visibility other than empty / public is refused with 8780 before the author check and the service (the nil
// service would panic if it were reached).
func TestCreatePost_RefusesPerPostVisibility(t *testing.T) {
	sk, pk := keypair(t)
	_, other := keypair(t)
	c := &PostsController{}

	for _, visibility := range []any{
		map[string]any{"scope": "friends"},
		map[string]any{"scope": "private"},
		map[string]any{"scope": "include", "includePubkeys": []string{other}},
		map[string]any{"scope": "exclude", "excludePubkeys": []string{other}},
		map[string]any{"scope": "public", "excludePubkeys": []string{other}},
		[]string{other},
	} {
		body := map[string]any{
			"event":      signEvt(t, sk, 3001, `{"content":"hello","mediaList":[]}`, nil),
			"visibility": visibility,
		}

		if code := doJSON(t, c.CreatePost, "/posts", "/posts", pk, body); code != xerror.ErrPostsVisibilityNotSupported.Code {
			t.Fatalf("visibility %v: code=%d, want %d", visibility, code, xerror.ErrPostsVisibilityNotSupported.Code)
		}
	}
}
