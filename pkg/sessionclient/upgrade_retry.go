package sessionclient

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// TransientRefusal reports whether err is an upgrade refused before any session existed: HTTP
// 502 or 503 with no session ID and no capacity code (ADR-095). Such a refusal is safe to retry
// with a fresh grant. A capacity refusal follows its Retry-After instead (ADR-090).
func TransientRefusal(err error) bool {
	var refused UpgradeError
	if !errors.As(err, &refused) {
		return false
	}
	return (refused.Status == http.StatusBadGateway || refused.Status == http.StatusServiceUnavailable) &&
		refused.SessionID == "" && refused.Code == ""
}

// UpgradeRetry is the client's quick retry of transient refusals: Tries retries within Budget
// of the first refusal, at Base, 3×Base, 9×Base…, each jittered between half and one and a
// half times. MaxDelay caps the jittered delay before honoring Retry-After.
type UpgradeRetry struct {
	Tries    int
	Budget   time.Duration
	Base     time.Duration
	MaxDelay time.Duration
	rand     func() float64
}

// DefaultUpgradeRetry covers the edge health-detection window with capped backoff (ADR-095).
func DefaultUpgradeRetry() UpgradeRetry {
	return UpgradeRetry{Tries: 10, Budget: 15 * time.Second, Base: 300 * time.Millisecond, MaxDelay: 2 * time.Second}
}

// Next returns the wait before retry number done+1, given the time spent since the first
// refusal, the refusal's Retry-After and the time left before the caller's deadline (0: none).
// It reports false when no retry fits.
func (p UpgradeRetry) Next(done int, spent, retryAfter, left time.Duration) (time.Duration, bool) {
	if done >= p.Tries {
		return 0, false
	}
	random := p.rand
	if random == nil {
		random = rand.Float64
	}
	base := p.Base
	for range done {
		base *= 3
	}
	wait := time.Duration(float64(base) * (0.5 + random()))
	if p.MaxDelay > 0 {
		wait = min(wait, p.MaxDelay)
	}
	wait = max(wait, retryAfter)
	if spent+wait > p.Budget || (left > 0 && wait >= left) {
		return 0, false
	}
	return wait, true
}

// GrantSource issues a fresh one-use session grant, for example from the app's backend.
type GrantSource func(context.Context) (string, error)

// DialWebSocketRetrying is DialWebSocket with the ADR-095 retry: an upgrade refused before any
// session existed is retried with a fresh grant on the bounded 15 s schedule. Individual
// requests retain the caller's deadline. It returns the retry count; other errors are final.
func DialWebSocketRetrying(ctx context.Context, endpoint string, grant GrantSource, protocols ...string) (*websocket.Conn, string, int, error) {
	policy := DefaultUpgradeRetry()
	var first time.Time
	for retries := 0; ; retries++ {
		credential, err := grant(ctx)
		if err != nil {
			return nil, "", retries, err
		}
		conn, id, err := DialWebSocket(ctx, endpoint, credential, protocols...)
		if err == nil || !TransientRefusal(err) {
			return conn, id, retries, err
		}
		if first.IsZero() {
			first = time.Now()
		}
		var refused UpgradeError
		errors.As(err, &refused)
		wait, ok := policy.Next(retries, time.Since(first), refused.RetryAfter, timeLeft(ctx))
		if !ok {
			return nil, "", retries, err
		}
		select {
		case <-ctx.Done():
			return nil, "", retries, err
		case <-time.After(wait):
		}
	}
}

// timeLeft is the time before ctx's deadline, or 0 when it has none.
func timeLeft(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return max(time.Until(deadline), time.Nanosecond)
}
