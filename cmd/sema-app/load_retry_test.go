package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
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

// Plan 31 M0 p25-l2: during an RDS failover the API held grant requests past their own 15 s
// bound, and the client treated that as final with most of its dial deadline left. A request
// that outlives its bound is retried while the caller's deadline has room.
func TestLoadGrantRequestThatHangsPastItsBoundIsRetried(t *testing.T) {
	previous := loadRequestTimeout
	loadRequestTimeout = 30 * time.Millisecond
	t.Cleanup(func() { loadRequestTimeout = previous })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// The first request hangs past the client's bound, as the API did mid-failover.
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"token":"sg_test"}}`))
	}))
	defer server.Close()
	var grant struct {
		Token string `json:"token"`
	}
	err := retryTransient(t.Context(), time.Millisecond, func(ctx context.Context) error {
		return loadJSON(ctx, server.Client(), http.MethodPost, server.URL+"/grants", "k", struct{}{}, &grant)
	})
	if err != nil || grant.Token != "sg_test" || calls.Load() != 2 {
		t.Fatalf("err %v token %q calls %d", err, grant.Token, calls.Load())
	}
	// The caller's own deadline still ends the attempt.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	calls.Store(0)
	if err := loadJSON(ctx, server.Client(), http.MethodPost, server.URL+"/grants", "k", struct{}{}, &grant); errors.Is(err, errAPIUnreachable) {
		t.Fatalf("an expired caller deadline must stay final, got %v", err)
	}
}
