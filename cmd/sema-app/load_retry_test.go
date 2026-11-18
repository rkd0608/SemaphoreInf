package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// A brief edge or API outage must not spend a load session: grant issuance and the usage
// read retry an unreachable API or a gateway-class status within their deadline, and stop at
// once on a refusal that retrying cannot fix (2026-11-18 edge-outage run: 32 sessions failed
// in the same millisecond, and the run ended on a usage read while the edge was down).
func TestLoadRetriesOnlyTransientAPIFailures(t *testing.T) {
	cases := []struct {
		name  string
		fail  error
		calls int
		ok    bool
	}{
		{"unreachable", errAPIUnreachable, 3, true},
		{"bad gateway", cliHTTPError{status: http.StatusBadGateway}, 3, true},
		{"unavailable", cliHTTPError{status: http.StatusServiceUnavailable}, 3, true},
		{"forbidden", cliHTTPError{status: http.StatusForbidden}, 1, false},
		{"invalid", errors.New("load API returned an invalid response"), 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			err := retryTransient(t.Context(), time.Millisecond, func(context.Context) error {
				calls++
				if calls < 3 {
					return c.fail
				}
				return nil
			})
			if calls != c.calls || (err == nil) != c.ok {
				t.Fatalf("calls %d err %v", calls, err)
			}
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := retryTransient(ctx, time.Millisecond, func(context.Context) error { return errAPIUnreachable })
	if !errors.Is(err, errAPIUnreachable) {
		t.Fatalf("retry past the deadline returned %v, want the last failure", err)
	}
}
