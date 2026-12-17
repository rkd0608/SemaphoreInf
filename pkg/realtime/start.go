package realtime

import (
	"context"
	"net/http"
	"time"
)

// StartRequest is one session's request to start a cold, start-on-request model (Plan 39 §9a).
type StartRequest struct {
	PayerOrgID string
	// PlaygroundUserID is set for playground sessions: the free-credit daily limit is per user.
	PlaygroundUserID string
	OwnerOrgID       string
	App              string
	ModelRef         string
	Revision         string
	// Strict is the payer's regime: a free-credit-only org may start at most one cold model a
	// day per user.
	Strict bool
}

// StartRequests records the cold starts sessions ask for, against the model's loss cap (ADR-152).
// R4-catalog implements it.
//
// RequestStart returns nil when the start may go ahead, ErrStartLimitReached (or a copy with
// its own RetryAfter) when the user's daily start is spent, ErrStartUnavailable when the loss cap
// or anything else forbids starting the model now, and any other error for an internal failure.
type StartRequests interface {
	RequestStart(ctx context.Context, req StartRequest) error
}

var (
	ErrStartLimitReached = &Error{Status: http.StatusTooManyRequests, Code: "start_limit_reached", Message: "this model is not running, and today's start request is used", Param: "model", RetryAfter: time.Hour}
	ErrStartUnavailable  = &Error{Status: http.StatusServiceUnavailable, Code: "start_unavailable", Message: "this model is not running and cannot be started now", Param: "model", RetryAfter: time.Minute}
)
