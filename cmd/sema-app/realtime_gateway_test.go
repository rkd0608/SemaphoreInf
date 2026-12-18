package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The front door is off by default and refuses to start without R4's resolver and billing,
// before the gateway touches the directory (store is nil here).
func TestDurableGatewayRealtimeNeedsR4(t *testing.T) {
	if realtimeServices != nil {
		t.Skip("this build registers the realtime services")
	}
	err := runDurableGateway(context.Background(), nil, "gw", "127.0.0.1:0", time.Second, admissionBounds{queue: time.Second}, drainBounds{}, true, false, nil, nil, nil, workerPathConfig{mode: "dial"}, true)
	if !errors.Is(err, errRealtimeUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

type appOnly struct{}

func (appOnly) ServeHTTP(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
func (appOnly) Drain()                                           {}
func (appOnly) Idle(context.Context) error                       { return nil }

func TestRealtimeRouterSendsOnlyRealtimePaths(t *testing.T) {
	var front []string
	router := realtimeRouter{drainingProxy: appOnly{}, front: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		front = append(front, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})}
	for path, want := range map[string]bool{
		"/v1/realtime": true, "/v1/realtime/calls": true, "/v1/realtime/client_secrets": true,
		"/v1/legacy-realtime/s1": false, "/v1/realtimex": false, "/v1/apps/echo/sessions": false,
	} {
		front = nil
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := len(front) == 1; got != want {
			t.Fatalf("%s: front door %v, want %v (status %d)", path, got, want, rec.Code)
		}
	}
}
