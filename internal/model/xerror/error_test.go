package xerror

import (
	"errors"
	"strings"
	"testing"
)

func TestWrap(t *testing.T) {
	cause := errors.New("connection refused")
	err := Wrap(ErrPostsCreateFailed, cause)

	var e *Error
	if !errors.As(err, &e) || e != ErrPostsCreateFailed {
		t.Fatalf("errors.As = %v", e)
	}
	if !errors.Is(err, ErrPostsCreateFailed) || !errors.Is(err, cause) {
		t.Fatal("errors.Is must find both the answer and the cause")
	}
	if !strings.Contains(err.Error(), "8714") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("Error() = %q", err.Error())
	}
	if Wrap(ErrPostsCreateFailed, nil) != error(ErrPostsCreateFailed) {
		t.Fatal("Wrap with a nil cause must return the answer itself")
	}
}

func TestIsServerFault(t *testing.T) {
	server := []*Error{ErrInternalServerError, ErrHealthCheckDbFailure, ErrPrivacyFetchFailed, ErrPostsCreateFailed,
		ErrPostsDeleteFailed, ErrInteractionsDeleteFailed, ErrRelationsBatchUpsertFailed, ErrRelationsFoundFailed,
		ErrNotifyProcessFailed}
	client := []*Error{ErrRequestParamsValidateError, ErrRequestHeaderRequired, ErrPrivacyMissingPubkey,
		ErrPrivacyInvalidScopeValue, ErrPostsEventNotFound, ErrPostsDeletePermissionDenied, ErrPostsContentTooLong,
		ErrInteractionsUnauthorized, ErrInteractionsNotFound, ErrInteractionsPermissionDenied,
		ErrRelationsTooManyItems, ErrNotifyInvalidSignature, ErrNotifyDuplicateRequest, ErrPostsVisibilityNotSupported}
	for _, e := range server {
		if !IsServerFault(e.Code) {
			t.Errorf("%d (%s) must be a server fault", e.Code, e.Msg)
		}
	}
	for _, e := range client {
		if IsServerFault(e.Code) {
			t.Errorf("%d (%s) must be a client error", e.Code, e.Msg)
		}
	}
}
