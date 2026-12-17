package xerror

import (
	"fmt"
)

type Error struct {
	Code int
	Msg  string
}

func (err *Error) Error() string {
	return fmt.Sprintf("code: %d, message: %s", err.Code, err.Msg)
}

func New(msg string, code int) *Error {
	return &Error{
		Code: code,
		Msg:  msg,
	}
}

// Wrap returns an error that answers the client exactly like e (errors.As finds e, errors.Is(err, e) holds) and
// carries cause for the one server-side log line of the request (written by response.Error). Use it where a server
// fault is turned into an answer, instead of logging the cause there. A nil cause returns e.
func Wrap(e *Error, cause error) error {
	if cause == nil {
		return e
	}
	return &wrapped{err: e, cause: cause}
}

type wrapped struct {
	err   *Error
	cause error
}

func (w *wrapped) Error() string { return w.err.Error() + ": " + w.cause.Error() }

func (w *wrapped) Unwrap() []error { return []error{w.err, w.cause} }

// serverFaultCodes are the codes answered when the server failed (database, Redis, an unexpected state), as opposed
// to a request that was refused (validation, not found, permission, limits).
var serverFaultCodes = map[int]bool{
	ErrInternalServerError.Code:          true,
	ErrHealthCheckDbFailure.Code:         true,
	ErrHealthCheckRedisFailure.Code:      true,
	ErrPrivacyCreateDefaultFailed.Code:   true,
	ErrPrivacyUpdateFailed.Code:          true,
	ErrPrivacyFetchFailed.Code:           true,
	ErrPostsCreateFailed.Code:            true,
	ErrPostsGetDetailFailed.Code:         true,
	ErrPostsDeleteFailed.Code:            true,
	ErrInteractionsCreateFailed.Code:     true,
	ErrInteractionsGetFailed.Code:        true,
	ErrInteractionsDeleteFailed.Code:     true,
	ErrRelationsUpsertFailed.Code:        true,
	ErrRelationsGetFriendsFailed.Code:    true,
	ErrRelationsGetForbiddenFailed.Code:  true,
	ErrRelationsGetMuteFailed.Code:       true,
	ErrRelationsGetOnlyChatFailed.Code:   true,
	ErrRelationsProcessFriendFailed.Code: true,
	ErrRelationsProcessBlockFailed.Code:  true,
	ErrRelationsBatchFindFailed.Code:     true,
	ErrRelationsBatchUpsertFailed.Code:   true,
	ErrRelationsFoundFailed.Code:         true,
	ErrNotifyProcessFailed.Code:          true,
}

// IsServerFault reports whether code is answered for a server-side fault (log at ERROR) rather than for a refused
// request (a client error: log at DEBUG).
func IsServerFault(code int) bool {
	return serverFaultCodes[code]
}

var (
	// ========== General system errors 8600-8619 ==========
	ErrInternalServerError        = &Error{Code: 8600, Msg: "internal server error"}
	ErrRequestParamsFormatError   = &Error{Code: 8601, Msg: "request params format error"}
	ErrRequestParamsValidateError = &Error{Code: 8602, Msg: "request params validate error"}
	ErrRequestHeaderRequired      = &Error{Code: 8603, Msg: "required request header is missing"}
	ErrAccessTokenValidateError   = &Error{Code: 8604, Msg: "access token validate error"}
	ErrHealthCheckDbFailure       = &Error{Code: 8605, Msg: "health failed, connect postgres DB failed"}
	ErrHealthCheckRedisFailure    = &Error{Code: 8606, Msg: "health failed, connect REDIS failed"}

	// File upload errors
	ErrMultipartFormReqJsonDataError  = &Error{Code: 8607, Msg: "JSON data field is empty or missing in the request"}
	ErrMultipartFormReqJsonParseError = &Error{Code: 8608, Msg: "Failed to parse JSON data, please ensure the JSON format is correct"}
	ErrMultipartFormReqFileError      = &Error{Code: 8609, Msg: "Failed to retrieve the file from the request, please ensure the file is included and the field name is correct"}

	// ========== Privacy setting errors 8610-8619 ==========
	ErrPrivacyMissingPubkey        = &Error{Code: 8610, Msg: "missing Pubkey in headers"}
	ErrPrivacyInvalidRequestFormat = &Error{Code: 8611, Msg: "invalid request format"}
	ErrPrivacyCreateDefaultFailed  = &Error{Code: 8612, Msg: "failed to create default privacy settings"}
	ErrPrivacyUpdateFailed         = &Error{Code: 8613, Msg: "failed to update privacy settings"}
	ErrPrivacyFetchFailed          = &Error{Code: 8614, Msg: "failed to fetch privacy settings"}
	ErrPrivacyInvalidScopeValue    = &Error{Code: 8615, Msg: "invalid friends view scope value, must be one of: 0, 3, 30, 180"}
	ErrPrivacyInvalidUrlFormat     = &Error{Code: 8616, Msg: "invalid moments background URL format"}
	ErrPrivacyUnknownSetting       = &Error{Code: 8617, Msg: "unknown privacy setting key"}
	ErrPrivacyTypeValidation       = &Error{Code: 8618, Msg: "privacy setting type validation failed"}

	// ========== Post errors 8700-8719 ==========
	ErrPostsInvalidRequestFormat   = &Error{Code: 8700, Msg: "Invalid request format"}
	ErrPostsInvalidEventKind       = &Error{Code: 8701, Msg: "invalid event kind for post, expected 3001"}
	ErrPostsInvalidPubkeyFormat    = &Error{Code: 8702, Msg: "invalid pubkey format, expected 64 hex characters"}
	ErrPostsInvalidEventIdFormat   = &Error{Code: 8703, Msg: "invalid event id format, expected 64 hex characters"}
	ErrPostsInvalidSignatureFormat = &Error{Code: 8704, Msg: "invalid signature format, expected 128 hex characters"}
	ErrPostsInvalidContentFormat   = &Error{Code: 8705, Msg: "invalid content format, expected JSON string"}
	ErrPostsContentTooLong         = &Error{Code: 8706, Msg: "content too long, maximum 5000 characters"}
	ErrPostsTooManyMediaItems      = &Error{Code: 8707, Msg: "too many media items, maximum 9 allowed"}
	ErrPostsUnsupportedMediaType   = &Error{Code: 8708, Msg: "unsupported media type"}
	ErrPostsEventAlreadyExists     = &Error{Code: 8709, Msg: "Event already exists"}
	ErrPostsEventNotFound          = &Error{Code: 8710, Msg: "Post not found"}
	ErrPostsIdRequired             = &Error{Code: 8711, Msg: "Post ID is required"}
	ErrPostsInvalidTimestamp       = &Error{Code: 8712, Msg: "invalid timestamp"}
	ErrPostsMissingRequiredFields  = &Error{Code: 8713, Msg: "missing required fields"}
	ErrPostsCreateFailed           = &Error{Code: 8714, Msg: "failed to create post"}
	ErrPostsGetDetailFailed        = &Error{Code: 8715, Msg: "failed to get post detail"}
	ErrPostsContentOrMediaRequired = &Error{Code: 8716, Msg: "content or mediaList must have at least one"}
	ErrPostsDeleteFailed           = &Error{Code: 8717, Msg: "failed to delete post"}
	ErrPostsDeletePermissionDenied = &Error{Code: 8718, Msg: "permission denied: only author can delete post"}
	ErrPostsIncompleteArticleInfo  = &Error{Code: 8719, Msg: "incomplete articleInfo, all fields are required"}

	// ========== Interaction errors 8720-8739 ==========
	ErrInteractionsInvalidRequestFormat   = &Error{Code: 8720, Msg: "Invalid interaction request format"}
	ErrInteractionsInvalidEventKind       = &Error{Code: 8721, Msg: "invalid event kind for interaction, expected 3002/3003"}
	ErrInteractionsInvalidType            = &Error{Code: 8722, Msg: "invalid interaction type"}
	ErrInteractionsInvalidPostIdFormat    = &Error{Code: 8723, Msg: "invalid post id format, expected 64 hex characters"}
	ErrInteractionsCreateFailed           = &Error{Code: 8724, Msg: "failed to create interaction"}
	ErrInteractionsGetFailed              = &Error{Code: 8725, Msg: "failed to get interactions"}
	ErrInteractionsUnauthorized           = &Error{Code: 8726, Msg: "pubkey mismatch in interaction event"}
	ErrInteractionsIdRequired             = &Error{Code: 8727, Msg: "Interaction ID is required"}
	ErrInteractionsInvalidEventIdFormat   = &Error{Code: 8728, Msg: "invalid interaction event id format, expected 64 hex characters"}
	ErrInteractionsInvalidPubkeyFormat    = &Error{Code: 8729, Msg: "invalid interaction pubkey format, expected 64 hex characters"}
	ErrInteractionsInvalidSignatureFormat = &Error{Code: 8730, Msg: "invalid interaction signature format, expected 128 hex characters"}
	ErrInteractionsMissingRequiredFields  = &Error{Code: 8731, Msg: "missing required fields in interaction event"}
	ErrInteractionsMissingRootReference   = &Error{Code: 8732, Msg: "interaction event must contain root post reference in tags"}
	ErrInteractionsInvalidTimestamp       = &Error{Code: 8733, Msg: "invalid interaction event timestamp"}
	ErrInteractionsNotFound               = &Error{Code: 8734, Msg: "interaction not found"}
	ErrInteractionsDeleteFailed           = &Error{Code: 8735, Msg: "failed to delete interaction"}
	ErrInteractionsDeletePermissionDenied = &Error{Code: 8736, Msg: "permission denied: only author can delete interaction"}
	ErrInteractionsPermissionDenied       = &Error{Code: 8737, Msg: "permission denied: can only interact with friends' posts"}
	ErrInteractionsReplyIdNotInTags       = &Error{Code: 8738, Msg: "replyID not found in event tags"}

	// ========== Relation management errors 8740-8759 ==========
	ErrRelationsInvalidMethod        = &Error{Code: 8740, Msg: "invalid method, must be 'upsert' or 'delete'"}
	ErrRelationsPubkeyRequired       = &Error{Code: 8741, Msg: "pubkey is required"}
	ErrRelationsTargetPubkeyRequired = &Error{Code: 8742, Msg: "pubkey and targetPubkey are required"}
	ErrRelationsInvalidRelationType  = &Error{Code: 8743, Msg: "invalid relation type"}
	ErrRelationsTypeRequired         = &Error{Code: 8744, Msg: "relation type is required"}
	ErrRelationsUpsertFailed         = &Error{Code: 8745, Msg: "failed to upsert relation"}
	ErrRelationsGetFriendsFailed     = &Error{Code: 8746, Msg: "failed to get friends list"}
	ErrRelationsGetForbiddenFailed   = &Error{Code: 8747, Msg: "failed to get forbidden view list"}
	ErrRelationsGetMuteFailed        = &Error{Code: 8748, Msg: "failed to get mute list"}
	ErrRelationsGetOnlyChatFailed    = &Error{Code: 8749, Msg: "failed to get only chat list"}
	ErrRelationsProcessFriendFailed  = &Error{Code: 8750, Msg: "failed to process friend relations"}
	ErrRelationsProcessBlockFailed   = &Error{Code: 8751, Msg: "failed to process block relations"}
	ErrRelationsBatchFindFailed      = &Error{Code: 8752, Msg: "failed to batch find relations"}
	ErrRelationsBatchUpsertFailed    = &Error{Code: 8753, Msg: "failed to batch upsert relations"}
	ErrRelationsFoundFailed          = &Error{Code: 8754, Msg: "failed to found relation"}
	ErrRelationsTooManyItems         = &Error{Code: 8755, Msg: "too many relations: the report exceeds the per-request or per-user limit"}

	// ========== Notification errors 8760-8779 ==========
	ErrNotifyInvalidRequestFormat        = &Error{Code: 8760, Msg: "invalid notify request format"}
	ErrNotifyInvalidPubkeyFormat         = &Error{Code: 8761, Msg: "invalid pubkey format, expected 64 hex characters"}
	ErrNotifyMissingSignature            = &Error{Code: 8762, Msg: "missing required signature headers"}
	ErrNotifyInvalidSignature            = &Error{Code: 8763, Msg: "invalid signature"}
	ErrNotifyInvalidTimestamp            = &Error{Code: 8764, Msg: "invalid or expired timestamp"}
	ErrNotifySignatureVerificationFailed = &Error{Code: 8765, Msg: "signature verification failed"}
	ErrNotifyDuplicateRequest            = &Error{Code: 8766, Msg: "duplicate online trigger request ignored"}
	ErrNotifyProcessFailed               = &Error{Code: 8767, Msg: "failed to process online trigger"}
	ErrNotifyUnauthorized                = &Error{Code: 8768, Msg: "unauthorized caller"}

	// ========== Post errors (continued) 8780-8799 ==========
	ErrPostsVisibilityNotSupported = &Error{Code: 8780, Msg: `per-post visibility is not supported: send no visibility, [] or {"scope":"public"}`}
)
