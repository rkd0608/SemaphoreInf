package realtime

import (
	"errors"
	"net/http"
	"time"
)

// Error is a refusal the /v1/realtime routes answer with OpenAI's error shape (ADR-151 §7.1):
//
//	{"error": {"type": "invalid_request_error", "code": "...", "message": "...", "param": "..."}}
//
// Resolver and SessionBilling implementations return these (or wrap them) for every refusal
// the caller should see. Any other error is an internal failure and answers 503.
type Error struct {
	Status  int
	Code    string
	Message string
	Param   string
	// RetryAfter is sent as Retry-After when positive (429 and 503 refusals).
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

// Is matches any *Error with the same Code, so errors.Is(err, ErrModelNotFound) holds for a
// copy that carries its own message or param.
func (e *Error) Is(target error) bool {
	var other *Error
	return errors.As(target, &other) && other.Code == e.Code
}

// With returns a copy carrying message and param; the code and status are unchanged.
func (e *Error) With(message, param string) *Error {
	c := *e
	c.Message, c.Param = message, param
	return &c
}

// Type is the OpenAI error type for the code.
func (e *Error) Type() string {
	switch e.Status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired, http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable, http.StatusInternalServerError:
		return "server_error"
	}
	return "invalid_request_error"
}

// The refusals of ADR-151 §7.1. Use With to add a message or param.
var (
	ErrInvalidModel         = &Error{Status: http.StatusBadRequest, Code: "invalid_model", Message: "model is missing or not a valid model reference", Param: "model"}
	ErrInvalidValue         = &Error{Status: http.StatusBadRequest, Code: "invalid_value"}
	ErrUnsupportedParameter = &Error{Status: http.StatusBadRequest, Code: "unsupported_parameter"}
	ErrInvalidAPIKey        = &Error{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "no valid API key with the models:invoke scope"}
	ErrInvalidGrant         = &Error{Status: http.StatusUnauthorized, Code: "invalid_grant", Message: "client secret is unknown, expired, revoked or already used"}
	ErrAPIKeyInBrowser      = &Error{Status: http.StatusUnauthorized, Code: "api_key_in_browser", Message: "a subprotocol may carry only a client secret (sg_...), never an API key"}
	ErrInsufficientCredit   = &Error{Status: http.StatusPaymentRequired, Code: "insufficient_credit", Message: "the organization's credit does not cover 60 seconds of this model"}
	ErrSpendLimitReached    = &Error{Status: http.StatusPaymentRequired, Code: "spend_limit_reached", Message: "the organization's monthly spend limit is reached"}
	ErrNotLicensedForAPI    = &Error{Status: http.StatusForbidden, Code: "model_not_licensed_for_api", Message: "this model's licence allows the playground only", Param: "model"}
	ErrPlaygroundOnly       = &Error{Status: http.StatusForbidden, Code: "model_playground_only", Message: "this model is available in the playground only", Param: "model"}
	ErrModelNotFound        = &Error{Status: http.StatusNotFound, Code: "model_not_found", Message: "the model does not exist or you do not have access to it", Param: "model"}
	ErrModelNotRealtime     = &Error{Status: http.StatusConflict, Code: "model_not_realtime", Message: "the app does not declare session.realtime_adapter", Param: "model"}
	ErrModelRetired         = &Error{Status: http.StatusGone, Code: "model_retired", Param: "model"}
	ErrConcurrencyLimit     = &Error{Status: http.StatusTooManyRequests, Code: "concurrency_limit_reached", Message: "the organization is at its live realtime session limit", RetryAfter: time.Second}
	ErrQueueFull            = &Error{Status: http.StatusTooManyRequests, Code: "queue_full", Message: "too many sessions are waiting for this model", RetryAfter: time.Second}
	// ErrModelSessionLimit is a metered (catalog) model at the session cap its owner set: a
	// limit of ours, not the payer's and not a lack of workers, so it neither sheds playground
	// sessions nor counts as capacity demand (hardening 2026-12-17; was capacity_busy).
	ErrModelSessionLimit = &Error{Status: http.StatusServiceUnavailable, Code: "model_session_limit", Message: "this model is at its live session limit", RetryAfter: time.Second}
	ErrCapacityBusy      = &Error{Status: http.StatusServiceUnavailable, Code: "capacity_busy", Message: "no capacity is available for this model right now", RetryAfter: time.Second}
	ErrCapacityStarting  = &Error{Status: http.StatusServiceUnavailable, Code: "capacity_starting", Message: "capacity for this model is starting", RetryAfter: time.Second}
	ErrOverloaded        = &Error{Status: http.StatusServiceUnavailable, Code: "overloaded", Message: "the gateway is overloaded", RetryAfter: time.Second}
)
