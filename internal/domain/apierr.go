package domain

import (
	"errors"
	"fmt"
	"net/http"
)

// API error codes are the stable contract for HTTP and MCP handlers.
const (
	CodeUnauthenticated = "unauthenticated"
	CodeForbidden       = "forbidden"
	CodeNotFound        = "not_found"
	CodeValidation      = "validation"
	CodeConflict        = "conflict"
	CodeMergePending    = "merge_in_progress"
	// CodeCalendarUnread is a refusal to answer with free times because a connected
	// outside calendar could not be read.
	CodeCalendarUnread    = "calendar_unavailable"
	CodeMailNotConfigured = "mail_not_configured"
	CodeAppendOnly        = "append_only"
	CodeRateLimited       = "rate_limited"
	// CodeIdempotencyConflict is an Idempotency-Key reused with a different body.
	CodeIdempotencyConflict = "idempotency_conflict"
	// CodeRequestRunning is a refusal because an earlier request has not finished. Nothing
	// changed, and the same call can be sent again.
	CodeRequestRunning = "request_in_progress"
	// CodeDuplicateEmail is an email address another user already has.
	CodeDuplicateEmail = "duplicate_email"
	// CodeFieldLocked is a field the caller's grant or capability does not let it set.
	CodeFieldLocked = "field_locked"
	// CodeBatchRejected is a bulk item that rejected its all-or-nothing batch; the
	// batch wrote nothing.
	CodeBatchRejected = "batch_rejected"
	// CodeRefundExceeds is a refund amount of zero or more than the payment's
	// remaining refundable balance (CORE-24).
	CodeRefundExceeds = "refund_exceeds_payment"
	// CodeGone is a link that worked once and no longer does: a used or expired file
	// share link (CORE-44).
	CodeGone = "gone"
)

// APIError is the JSON body the API wave should return.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
	// Details names other records the refusal is about, such as payment_id.
	Details map[string]any `json:"details,omitempty"`
}

// IdemRefusal carries the recorded refusal of an idempotent layout write: the change
// rolled back inside the key's transaction, but the refusal itself is persisted under
// that key, with the key's lock still held, so a retry replays the refusal instead of
// re-running the refused change.
type IdemRefusal struct {
	Status int
	Body   []byte
}

func (e *IdemRefusal) Error() string { return "idempotent refusal" }

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Field != "" {
		return fmt.Sprintf("%s: %s: %s", e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// HTTPStatus maps the code to the status the API serves.
func (e *APIError) HTTPStatus() int {
	if e == nil {
		return http.StatusInternalServerError
	}
	switch e.Code {
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodeForbidden, CodeFieldLocked, "scope_denied", "password_change_required", "csrf_required":
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeValidation, CodeRefundExceeds:
		return http.StatusBadRequest
	case CodeConflict, CodeMailNotConfigured, CodeAppendOnly, CodeIdempotencyConflict, CodeDuplicateEmail, CodeRequestRunning:
		return http.StatusConflict
	case CodeMergePending, CodeCalendarUnread:
		return http.StatusServiceUnavailable
	case "too_large", "payload_too_large":
		return http.StatusRequestEntityTooLarge
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeBatchRejected:
		return http.StatusUnprocessableEntity
	case CodeGone:
		return http.StatusGone
	default:
		return http.StatusInternalServerError
	}
}

// BatchRejected marks an item's error as rejecting its all-or-nothing batch
// (batch_rejected, 422), as the contract's bulk routes list. Access errors stay as they
// are, so an inaccessible record is still not_found and a missing scope still denied;
// an error that is not an APIError is a fault and passes through.
func BatchRejected(err error) error {
	var api *APIError
	if !errors.As(err, &api) {
		return err
	}
	switch api.Code {
	case CodeNotFound, CodeForbidden, CodeUnauthenticated, CodeFieldLocked, CodeIdempotencyConflict, CodeBatchRejected, "scope_denied":
		return err
	}
	out := *api
	out.Code = CodeBatchRejected
	return &out
}

// Unauthenticated constructs a 401 error.
func Unauthenticated(message string) *APIError {
	return &APIError{Code: CodeUnauthenticated, Message: message}
}

// Forbidden constructs a 403 error.
func Forbidden(message string) *APIError {
	return &APIError{Code: CodeForbidden, Message: message}
}

// NotFound constructs a 404 error.
func NotFound(entity string) *APIError {
	return &APIError{Code: CodeNotFound, Message: entity + " not found"}
}

// Invalid constructs a 400 error for one field.
func Invalid(field, message string) *APIError {
	return &APIError{Code: CodeValidation, Message: message, Field: field}
}

// FieldLocked constructs a 403 error for a field outside the caller's grant.
func FieldLocked(field, message string) *APIError {
	return &APIError{Code: CodeFieldLocked, Message: message, Field: field}
}

// Conflict constructs a 409 error.
func Conflict(message string) *APIError {
	return &APIError{Code: CodeConflict, Message: message}
}

// RequestRunning is the retryable 409 for work an earlier request has not finished.
func RequestRunning(message string) *APIError {
	return &APIError{Code: CodeRequestRunning, Message: message}
}

// AppendOnly constructs a 409 error for a ledger or version that cannot change.
func AppendOnly(entity string) *APIError {
	return &APIError{Code: CodeAppendOnly, Message: entity + " cannot be changed"}
}

// RateLimited constructs a 429 error.
func RateLimited() *APIError {
	return &APIError{Code: CodeRateLimited, Message: "rate limit exceeded"}
}

// RefundExceeds constructs a 400 for a refund that exceeds the payment.
func RefundExceeds(message string) *APIError {
	return &APIError{Code: CodeRefundExceeds, Message: message, Field: "amount_cents"}
}

// MailNotConfigured tells a sender how an administrator can enable system email.
func MailNotConfigured() *APIError {
	return &APIError{Code: CodeMailNotConfigured, Message: "Email isn't set up yet. An administrator can set it up under Settings."}
}
