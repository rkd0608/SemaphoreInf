package loadtest

import (
	"context"
	"testing"
	"time"
)

// ADR-090: a browser WebRTC session refused for capacity is retried after the refusal's
// Retry-After with a fresh one-use grant, within its dial deadline.
func TestBrowserCapacityRefusalIsRetriedWithAFreshGrant(t *testing.T) {
	grants, attempts := 0, 0
	issue := func(context.Context) (string, error) { grants++; return "grant", nil }
	attempt := func(_ context.Context, _ string, r Result) Result {
		attempts++
		if attempts == 1 {
			r.Outcome, r.Reason, r.RetryAfterMS = OutcomeRefused, "HTTP 503 capacity_busy", 200
			return r
		}
		r.Outcome = OutcomeOK
		return r
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := time.Now()
	got := retryBrowserAttempt(ctx, Result{Index: 3}, issue, attempt)
	if got.Outcome != OutcomeOK || got.CapacityRetries != 1 || grants != 2 || attempts != 2 || got.Index != 3 {
		t.Fatalf("result %+v grants %d attempts %d", got, grants, attempts)
	}
	if time.Since(started) < 200*time.Millisecond {
		t.Fatal("retried before the refusal's Retry-After")
	}
}

func TestBrowserRefusalWithoutTimeLeftIsReported(t *testing.T) {
	attempts := 0
	issue := func(context.Context) (string, error) { return "grant", nil }
	attempt := func(_ context.Context, _ string, r Result) Result {
		attempts++
		r.Outcome, r.RetryAfterMS = OutcomeRefused, 10_000
		return r
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if got := retryBrowserAttempt(ctx, Result{}, issue, attempt); got.Outcome != OutcomeRefused || attempts != 1 {
		t.Fatalf("result %+v after %d attempts", got, attempts)
	}
}

// ADR-095: a browser admission refused 502 or 503 before any session existed is retried at once
// with a fresh grant; one that names a session or a capacity code is not.
func TestBrowserEdgeRefusalIsRetriedQuickly(t *testing.T) {
	refuse := func(status int, reason, session string) func(context.Context, string, Result) Result {
		attempts := 0
		return func(_ context.Context, _ string, r Result) Result {
			attempts++
			if attempts <= 2 {
				r.Outcome, r.Reason, r.AdmissionStatus, r.SessionID = OutcomeRefused, reason, status, session
				return r
			}
			r.Outcome = OutcomeOK
			return r
		}
	}
	issue := func(context.Context) (string, error) { return "grant", nil }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if got := retryBrowserAttempt(ctx, Result{}, issue, refuse(502, "HTTP 502", "")); got.Outcome != OutcomeOK || got.EdgeRetries != 2 || got.CapacityRetries != 0 {
		t.Fatalf("balancer 502: %+v", got)
	}
	if got := retryBrowserAttempt(ctx, Result{}, issue, refuse(503, "HTTP 503", "")); got.Outcome != OutcomeOK || got.EdgeRetries != 2 {
		t.Fatalf("draining 503: %+v", got)
	}
	// Admitted, then refused: that session stands, and nothing retries it quickly.
	if got := retryBrowserAttempt(ctx, Result{}, issue, refuse(503, "HTTP 503", "0123456789abcdef0123456789abcdef")); got.Outcome != OutcomeRefused || got.EdgeRetries != 0 {
		t.Fatalf("named session: %+v", got)
	}
	// A capacity refusal without Retry-After is final, as before.
	if got := retryBrowserAttempt(ctx, Result{}, issue, refuse(503, "HTTP 503 capacity_busy", "")); got.Outcome != OutcomeRefused || got.EdgeRetries != 0 {
		t.Fatalf("capacity refusal: %+v", got)
	}
	// Refused every time: at most 3 quick retries, within about 5 s.
	always := func(_ context.Context, _ string, r Result) Result {
		r.Outcome, r.Reason, r.AdmissionStatus = OutcomeRefused, "HTTP 502", 502
		return r
	}
	started := time.Now()
	if got := retryBrowserAttempt(ctx, Result{}, issue, always); got.Outcome != OutcomeRefused || got.EdgeRetries < 1 || got.EdgeRetries > 3 || time.Since(started) > 6*time.Second {
		t.Fatalf("always refused: %+v after %v", got, time.Since(started))
	}
}

func TestBrowserEdgeRetryCanBeTurnedOffForComparison(t *testing.T) {
	attempts := 0
	issue := func(context.Context) (string, error) { return "grant", nil }
	attempt := func(_ context.Context, _ string, r Result) Result {
		attempts++
		r.Outcome, r.Reason, r.AdmissionStatus = OutcomeRefused, "HTTP 502", 502
		return r
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got := retryBrowserAttemptWith(ctx, Result{}, issue, attempt, false); got.Outcome != OutcomeRefused || attempts != 1 || got.EdgeRetries != 0 {
		t.Fatalf("result %+v after %d attempts", got, attempts)
	}
}
