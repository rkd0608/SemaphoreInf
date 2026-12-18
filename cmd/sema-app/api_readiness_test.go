package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakePinger struct {
	mu    sync.Mutex
	err   error
	calls atomic.Int64
}

func (f *fakePinger) set(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakePinger) Ping(context.Context) error {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func apiReadyStatus(h http.Handler, path string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

// /readyz answers 200 while the database answers, 503 when it does not or once the API is
// stopping; other paths reach the API. Pings are cached so a fast health check is cheap.
func TestAPIReadiness(t *testing.T) {
	db := &fakePinger{}
	ctx, stop := context.WithCancel(context.Background())
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	r := newAPIReadiness(ctx, db, 50*time.Millisecond)
	h := r.wrap(api)
	if got := apiReadyStatus(h, "/readyz"); got != http.StatusOK {
		t.Fatalf("ready: %d", got)
	}
	apiReadyStatus(h, "/readyz")
	if db.calls.Load() != 1 {
		t.Fatalf("pings %d, want 1 (cached)", db.calls.Load())
	}
	if got := apiReadyStatus(h, "/v1/orgs"); got != http.StatusTeapot {
		t.Fatalf("api path: %d", got)
	}
	db.set(errors.New("down"))
	time.Sleep(60 * time.Millisecond)
	if got := apiReadyStatus(h, "/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("db down: %d", got)
	}
	db.set(nil)
	time.Sleep(60 * time.Millisecond)
	if got := apiReadyStatus(h, "/readyz"); got != http.StatusOK {
		t.Fatalf("db back: %d", got)
	}
	stop()
	if got := apiReadyStatus(h, "/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("stopping: %d", got)
	}
}

