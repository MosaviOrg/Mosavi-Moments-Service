package req

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/nbd-wtf/go-nostr"
)

// Event-author check errors of the write endpoints.
// The controller maps these three kinds to the external error codes; do not put request content in the messages (the caller logs a prefix as needed).
var (
	// ErrEventPubkeyMismatch: event.pubkey differs from the Pubkey header whose signature was verified by the gateway (impersonation)
	ErrEventPubkeyMismatch = errors.New("event pubkey mismatch with request pubkey")
	// ErrEventIDMismatch: event.id is not the sha256 of the NIP-01 serialization (the content was modified or the id was forged)
	ErrEventIDMismatch = errors.New("event id does not match event content")
	// ErrEventSignatureInvalid: event.sig is not a valid BIP-340 schnorr signature of the id by event.pubkey
	ErrEventSignatureInvalid = errors.New("invalid event signature")
)

// VerifyAuthor verifies that the event was really signed by the current requester. Every write endpoint that receives a Nostr event
// (post / comment / reply / like) must call it before persisting.
//
//  1. event.pubkey must equal the Pubkey request header (the gateway verifies the signature of this header,
//     see requestVerifyHandler; /v1/moments/* has verify_sign=true). The comparison is case-insensitive,
//     consistent with how DeleteInteraction and others lowercase the header pubkey.
//  2. event.id must equal the sha256 of the NIP-01 serialization [0,pubkey,created_at,kind,tags,content].
//  3. event.sig must be a valid schnorr signature of that id by event.pubkey (go-nostr CheckSignature).
//
// Step 1 alone blocks impersonation (the author is taken from event.pubkey when persisting); steps 2 and 3 guarantee that the stored content
// is what the author signed, and that the author cannot be forged even when a request bypasses the gateway and reaches this service directly.
func (e *NostrEvent) VerifyAuthor(headerPubkey string) error {
	if headerPubkey == "" || !strings.EqualFold(e.Pubkey, headerPubkey) {
		return ErrEventPubkeyMismatch
	}

	tags := make(nostr.Tags, 0, len(e.Tags))
	for _, t := range e.Tags {
		tags = append(tags, nostr.Tag(t))
	}

	evt := nostr.Event{
		// CheckID compares in lowercase hex; if a client sends the id in uppercase, it is lowercased only for the comparison and the stored value is unchanged
		ID:        strings.ToLower(e.ID),
		PubKey:    e.Pubkey,
		CreatedAt: nostr.Timestamp(e.CreatedAt),
		Kind:      e.Kind,
		Tags:      tags,
		Content:   e.Content,
		Sig:       e.Sig,
	}

	if !evt.CheckID() && !checkIDMoshiCompat(&evt) {
		return ErrEventIDMismatch
	}
	// The signature is verified (BIP-340) against event.id (the id has been confirmed to match the content).
	// evt.CheckSignature() is not used: it recomputes the hash from the standard serialization, and ids from the Moshi-compatible branch would be misjudged.
	if !verifySchnorr(evt.PubKey, evt.ID, evt.Sig) {
		return ErrEventSignatureInvalid
	}

	return nil
}

// When serializing, Android (Moshi) writes U+2028 / U+2029 as the escape sequences   /  , while NIP-01 and go-nostr output them as they are.
// The two differ only when a string contains these two characters; in the serialized result they can only appear inside strings,
// so replacing the raw bytes in the standard serialization with the escaped text yields Moshi's serialization.
var (
	lineSep      = []byte(" ")
	paraSep      = []byte(" ")
	lineSepMoshi = []byte(` `)
	paraSepMoshi = []byte(` `)
)

func checkIDMoshiCompat(evt *nostr.Event) bool {
	ser := evt.Serialize()
	if !bytes.Contains(ser, lineSep) && !bytes.Contains(ser, paraSep) {
		return false
	}

	ser = bytes.ReplaceAll(ser, lineSep, lineSepMoshi)
	ser = bytes.ReplaceAll(ser, paraSep, paraSepMoshi)
	h := sha256.Sum256(ser)

	return hex.EncodeToString(h[:]) == evt.ID
}

func verifySchnorr(pubkeyHex, idHex, sigHex string) bool {
	pk, err := hex.DecodeString(pubkeyHex)
	if err != nil {
		return false
	}

	pubkey, err := schnorr.ParsePubKey(pk)
	if err != nil {
		return false
	}

	id, err := hex.DecodeString(idHex)
	if err != nil || len(id) != 32 {
		return false
	}

	s, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}

	sig, err := schnorr.ParseSignature(s)
	if err != nil {
		return false
	}

	return sig.Verify(id, pubkey)
}
