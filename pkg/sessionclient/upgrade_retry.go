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
// half times.
type UpgradeRetry struct {
	Tries  int
	Budget time.Duration
	Base   time.Duration
	rand   func() float64
}

// DefaultUpgradeRetry is about 3 tries in 5 s (ADR-095).
func DefaultUpgradeRetry() UpgradeRetry {
	return UpgradeRetry{Tries: 3, Budget: 5 * time.Second, Base: 300 * time.Millisecond}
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
	wait = max(wait, retryAfter)
	if spent+wait > p.Budget || (left > 0 && wait >= left) {
		return 0, false
	}
	return wait, true
}

// GrantSource issues a fresh one-use session grant, for example from the app's backend.
type GrantSource func(context.Context) (string, error)

// DialWebSocketRetrying is DialWebSocket with the ADR-095 retry: an upgrade refused before any
// session existed is tried again with a fresh grant, about 3 times in 5 s. It returns how many
// retries it made. Any other refusal or error is returned at once.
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
