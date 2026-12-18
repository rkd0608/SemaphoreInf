package realtime

import (
	"net/http"
	"time"
)

// Test-key mode and playground limits (Plan 39 §9a, orchestrator decisions 2026-12-17).

// MaxSimulateBytes bounds a test grant's x_semafore.simulate object.
const MaxSimulateBytes = 2048

// Playground sessions run in the strict regime with these limits, locked (§9a): they are
// free, so they are short, end quickly when idle, and never queue.
const (
	PlaygroundMaxSessionSeconds  = 300
	PlaygroundIdleTimeoutSeconds = 60
)

var (
	// ErrTestModelOnly refuses a test credential naming a model without Resolution.TestMode.
	ErrTestModelOnly = &Error{Status: http.StatusForbidden, Code: "test_key_model", Message: "test keys open only test models (semafore/echo, semafore/fake-turn, semafore/fake-duplex)", Param: "model"}
	// ErrTestRateLimited is a test credential over its gateway-local session rate.
	ErrTestRateLimited = &Error{Status: http.StatusTooManyRequests, Code: "test_rate_limited", Message: "too many test sessions; slow down", RetryAfter: 10 * time.Second}
	// ErrPlaygroundBusy refuses a playground session when its network already holds the
	// gateway-local limit of live playground sessions.
	ErrPlaygroundBusy = &Error{Status: http.StatusTooManyRequests, Code: "playground_limit_reached", Message: "too many playground sessions from this network", RetryAfter: 30 * time.Second}
	// ErrPlaygroundShed refuses (or ends) a free playground session so a paying one can use
	// the capacity (§9a admission priority).
	ErrPlaygroundShed = &Error{Status: http.StatusServiceUnavailable, Code: "playground_capacity", Message: "the playground is busy; try again shortly", RetryAfter: 30 * time.Second}
)
