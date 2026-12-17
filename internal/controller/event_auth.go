package controller

import (
	"errors"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
)

// verifyEventAuthor is the event-author check shared by the write entry points (post / comment / reply / like).
// nil means the check passed; otherwise the error to return directly to the client:
//   - event.pubkey differs from the Pubkey request header -> ErrInteractionsUnauthorized (8726 pubkey mismatch)
//   - id does not match the content / invalid signature -> sigErr (8704 for posts, 8730 for interactions; the existing signature error codes are reused and no new code unknown to clients is added)
func verifyEventAuthor(event *req.NostrEvent, headerPubkey string, sigErr *xerror.Error) *xerror.Error {
	err := event.VerifyAuthor(headerPubkey)
	if err == nil {
		return nil
	}

	// A refused request (client error): INFO, not WARN; the answer itself is logged at DEBUG by response.Error.
	log.Infof("event author verification failed: reason=%v kind=%d eventId=%s eventPubkey=%s headerPubkey=%s",
		err, event.Kind, shortHex(event.ID), logmask.Pubkey(event.Pubkey), logmask.Pubkey(headerPubkey))

	if errors.Is(err, req.ErrEventPubkeyMismatch) {
		return xerror.ErrInteractionsUnauthorized
	}

	return sigErr
}

func shortHex(s string) string {
	if len(s) > 16 {
		return s[:16]
	}

	return s
}
