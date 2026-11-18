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
