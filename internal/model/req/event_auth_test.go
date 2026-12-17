package req

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/nbd-wtf/go-nostr"
)

// signedEvent signs an event with sk per NIP-01 and converts it to the NostrEvent of the request body.
func signedEvent(t *testing.T, sk string, kind int, content string, tags [][]string) NostrEvent {
	t.Helper()

	nt := make(nostr.Tags, 0, len(tags))
	for _, tg := range tags {
		nt = append(nt, nostr.Tag(tg))
	}

	evt := nostr.Event{CreatedAt: 1765400000, Kind: kind, Tags: nt, Content: content}

	err := evt.Sign(sk)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	return NostrEvent{
		Kind: evt.Kind, ID: evt.ID, Pubkey: evt.PubKey, CreatedAt: int64(evt.CreatedAt),
		Content: evt.Content, Sig: evt.Sig, Tags: tags,
	}
}

func newKey(t *testing.T) (string, string) {
	t.Helper()

	sk := nostr.GeneratePrivateKey()

	pk, err := nostr.GetPublicKey(sk)
	if err != nil {
		t.Fatal(err)
	}

	return sk, pk
}

func TestVerifyAuthor_ValidPost(t *testing.T) {
	sk, pk := newKey(t)

	ev := signedEvent(t, sk, 3001, `{"content":"hello 你好 <b>& ","mediaList":[]}`, nil)

	err := ev.VerifyAuthor(pk)
	if err != nil {
		t.Fatalf("valid event rejected: %v", err)
	}
	// A header pubkey that differs only in case is treated as the same person
	err = ev.VerifyAuthor(strings.ToUpper(pk))
	if err != nil {
		t.Fatalf("upper-case header rejected: %v", err)
	}
}

func TestVerifyAuthor_ValidReplyWithTags(t *testing.T) {
	sk, pk := newKey(t)
	tags := [][]string{
		{"e", strings.Repeat("a", 64), "root"},
		{"e", strings.Repeat("b", 64), "reply"},
		{"p", strings.Repeat("c", 64), "reply"},
	}

	ev := signedEvent(t, sk, 3002, `{"content":"reply","mediaList":[]}`, tags)

	err := ev.VerifyAuthor(pk)
	if err != nil {
		t.Fatalf("valid reply rejected: %v", err)
	}
}

func TestVerifyAuthor_EmptyTagsNilOrEmpty(t *testing.T) {
	sk, pk := newKey(t)
	ev := signedEvent(t, sk, 3003, "", nil)

	ev.Tags = [][]string{} // whether the client sends [] or nothing, the serialization is []

	err := ev.VerifyAuthor(pk)
	if err != nil {
		t.Fatalf("empty tags rejected: %v", err)
	}
}

func TestVerifyAuthor_UpperCaseID(t *testing.T) {
	sk, pk := newKey(t)
	ev := signedEvent(t, sk, 3003, "", nil)

	ev.ID = strings.ToUpper(ev.ID)

	err := ev.VerifyAuthor(pk)
	if err != nil {
		t.Fatalf("upper-case id rejected: %v", err)
	}
}

// Impersonation: the attacker uses their own header pubkey and puts the victim's pubkey in the body (the original vulnerability)
func TestVerifyAuthor_ImpersonationRejected(t *testing.T) {
	victimSK, _ := newKey(t)
	_, attackerPK := newKey(t)

	ev := signedEvent(t, victimSK, 3001, `{"content":"x"}`, nil)

	err := ev.VerifyAuthor(attackerPK)
	if !errors.Is(err, ErrEventPubkeyMismatch) {
		t.Fatalf("want pubkey mismatch, got %v", err)
	}
}

// Impersonation: the attacker also puts the victim's pubkey in the header (direct connection bypassing the gateway), but cannot produce the victim's signature
func TestVerifyAuthor_ForgedSignatureRejected(t *testing.T) {
	_, victimPK := newKey(t)
	attackerSK, _ := newKey(t)
	ev := signedEvent(t, attackerSK, 3001, `{"content":"x"}`, nil)
	ev.Pubkey = victimPK
	// Recompute the id from the victim's pubkey so that the id check passes and only the signature is wrong
	nt := nostr.Event{PubKey: victimPK, CreatedAt: nostr.Timestamp(ev.CreatedAt), Kind: ev.Kind, Tags: nostr.Tags{}, Content: ev.Content}

	ev.ID = nt.GetID()

	err := ev.VerifyAuthor(victimPK)
	if !errors.Is(err, ErrEventSignatureInvalid) {
		t.Fatalf("want signature invalid, got %v", err)
	}
}

// Tampering: the content was changed after signing, so the id no longer matches
func TestVerifyAuthor_TamperedContentRejected(t *testing.T) {
	sk, pk := newKey(t)
	ev := signedEvent(t, sk, 3002, `{"content":"original"}`, nil)

	ev.Content = `{"content":"tampered"}`

	err := ev.VerifyAuthor(pk)
	if !errors.Is(err, ErrEventIDMismatch) {
		t.Fatalf("want id mismatch, got %v", err)
	}
}

// Tampering: the id is recomputed after changing the content, but the signature is still that of the old id
func TestVerifyAuthor_RecomputedIDWithOldSigRejected(t *testing.T) {
	sk, pk := newKey(t)
	ev := signedEvent(t, sk, 3002, `{"content":"original"}`, nil)
	ev.Content = `{"content":"tampered"}`
	nt := nostr.Event{PubKey: pk, CreatedAt: nostr.Timestamp(ev.CreatedAt), Kind: ev.Kind, Tags: nostr.Tags{}, Content: ev.Content}

	ev.ID = nt.GetID()

	err := ev.VerifyAuthor(pk)
	if !errors.Is(err, ErrEventSignatureInvalid) {
		t.Fatalf("want signature invalid, got %v", err)
	}
}

func TestVerifyAuthor_MissingHeaderRejected(t *testing.T) {
	sk, _ := newKey(t)

	ev := signedEvent(t, sk, 3003, "", nil)

	err := ev.VerifyAuthor("")
	if !errors.Is(err, ErrEventPubkeyMismatch) {
		t.Fatalf("want pubkey mismatch, got %v", err)
	}
}

func TestVerifyAuthor_GarbageSigRejected(t *testing.T) {
	sk, pk := newKey(t)
	ev := signedEvent(t, sk, 3003, "", nil)

	ev.Sig = strings.Repeat("z", 128)

	err := ev.VerifyAuthor(pk)
	if !errors.Is(err, ErrEventSignatureInvalid) {
		t.Fatalf("want signature invalid, got %v", err)
	}
}

// Android (Moshi) escapes U+2028/U+2029 before computing the id; the server must accept such an id
func TestVerifyAuthor_MoshiEscapedLineSeparator(t *testing.T) {
	sk, pk := newKey(t)
	content := "line para end"
	base := nostr.Event{PubKey: pk, CreatedAt: 1765400000, Kind: 3002, Tags: nostr.Tags{}, Content: content}
	ser := string(base.Serialize())
	ser = strings.ReplaceAll(ser, " ", ` `)
	ser = strings.ReplaceAll(ser, " ", ` `)
	h := sha256.Sum256([]byte(ser))
	skb, _ := hex.DecodeString(sk)
	priv, _ := btcec.PrivKeyFromBytes(skb)

	sig, err := schnorr.Sign(priv, h[:])
	if err != nil {
		t.Fatal(err)
	}

	ev := NostrEvent{Kind: 3002, ID: hex.EncodeToString(h[:]), Pubkey: pk, CreatedAt: 1765400000, Content: content, Sig: hex.EncodeToString(sig.Serialize())}

	err = ev.VerifyAuthor(pk)
	if err != nil {
		t.Fatalf("moshi-style id rejected: %v", err)
	}
	// An event with the same content signed by a standard implementation passes as well
	std := signedEvent(t, sk, 3002, content, nil)

	err = std.VerifyAuthor(pk)
	if err != nil {
		t.Fatalf("standard id rejected: %v", err)
	}
}
