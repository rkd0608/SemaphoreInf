package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestReadinessAnswersOnlyWhileServing(t *testing.T) {
	var serving atomic.Bool
	serving.Store(true)
	r := NewReadiness(serving.Load)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := WithReadiness(r, next)
	check := func(method string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, ReadinessPath, nil))
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
	if code, body := check(http.MethodGet); code != http.StatusOK || body != "ready" {
		t.Fatalf("serving: %d %q", code, body)
	}
	if code, _ := check(http.MethodHead); code != http.StatusOK {
		t.Fatalf("HEAD: %d", code)
	}
	if code, _ := check(http.MethodPost); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", code)
	}
	serving.Store(false)
	if code, body := check(http.MethodGet); code != http.StatusServiceUnavailable || body != "unavailable" {
		t.Fatalf("lease lost: %d %q", code, body)
	}
	serving.Store(true)
	r.Fail()
	if code, body := check(http.MethodGet); code != http.StatusServiceUnavailable || body != "draining" {
		t.Fatalf("failed: %d %q", code, body)
	}
	// Every other path still reaches the proxy.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/apps/echo/sessions", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("proxy path: %d", rec.Code)
	}
	if NewReadiness(nil).serving() != true {
		t.Fatal("nil serving must mean serving")
	}
}

func TestAppProxyDrainRefusesNewSessionsAndKeepsLiveOnes(t *testing.T) {
	a := &testAppAuthority{endpoint: appBackend(t).URL + "/echo", idle: time.Minute, max: time.Minute}
	proxy, server := testAppProxy(t, a)
	live := dialApp(t, server)
	proxy.Drain()
	// A new session is refused with a retry hint and no session ID.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + strings.Repeat("s", 32)}}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" || resp.Header.Get("X-Semaphore-Session-ID") != "" {
		t.Fatalf("draining refusal: %v %v", resp, err)
	}
	// The live session still relays.
	if err := live.Write(ctx, websocket.MessageText, []byte("still here")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := live.Read(ctx); err != nil || string(data) != "still here" {
		t.Fatalf("live session during drain: %q %v", data, err)
	}
	short, done := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer done()
	if err := proxy.Idle(short); err == nil {
		t.Fatal("idle while a session is live")
	}
	_ = live.Close(websocket.StatusNormalClosure, "")
	waitIdle, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if err := proxy.Idle(waitIdle); err != nil {
		t.Fatalf("not idle after the session ended: %v", err)
	}
	a.mu.Lock()
	acquires := a.acquires
	a.mu.Unlock()
	if acquires != 1 {
		t.Fatalf("%d admissions, want only the live session", acquires)
	}
}
