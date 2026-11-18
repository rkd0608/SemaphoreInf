package gateway

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

type testAppAuthority struct {
	mu                            sync.Mutex
	endpoint                      string
	idle, max                     time.Duration
	acquires, connected, releases int
	reason                        string
	touched                       bool
}

func (a *testAppAuthority) Acquire(context.Context, string, string) (appcontrol.Lease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.acquires++
	return appcontrol.Lease{SessionID: "test-session", TenantID: "tenant", App: "echo", Endpoint: a.endpoint, IdleTimeout: a.idle, MaxDuration: a.max}, nil
}

func (a *testAppAuthority) Connected(context.Context, appcontrol.Lease) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.connected++
	return nil
}

func (a *testAppAuthority) Release(_ context.Context, _ appcontrol.Lease, reason string, touched bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.releases++
	a.reason = reason
	a.touched = touched
	return nil
}

func appBackend(t *testing.T) *httptest.Server {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("platform bearer leaked upstream")
		}
		c, e := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"opaque"}})
		if e != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(4 << 20)
		for {
			kind, data, e := c.Read(r.Context())
			if e != nil {
				return
			}
			if e = c.Write(r.Context(), kind, data); e != nil {
				return
			}
		}
	}))
	t.Cleanup(backend.Close)
	return backend
}

func testAppProxy(t *testing.T, a *testAppAuthority) (*AppProxy, *httptest.Server) {
	t.Helper()
	proxy, e := NewAppProxy(AppProxyConfig{Authority: a, Policies: []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}}, MaxMessageBytes: 4 << 20})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if e := proxy.Close(ctx); e != nil {
			t.Error(e)
		}
		server.Close()
	})
	return proxy, server
}

func dialApp(t *testing.T, server *httptest.Server) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c, _, e := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions?opaque=1", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("s", 32)}}, Subprotocols: []string{"opaque", "other"}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	c.SetReadLimit(4 << 20)
	return c
}

func waitAppRelease(t *testing.T, a *testAppAuthority) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		released, reason := a.releases, a.reason
		a.mu.Unlock()
		if released == 1 {
			return reason
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("session release did not complete")
	return ""
}

func TestAppProxyPreservesPayloadsAndSubprotocolWithoutParsing(t *testing.T) {
	backend := appBackend(t)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 5 * time.Second}
	_, server := testAppProxy(t, a)
	c := dialApp(t, server)
	if c.Subprotocol() != "opaque" {
		t.Fatal("subprotocol lost")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for _, kind := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		payload := bytes.Repeat([]byte("not-json;\x00arbitrary-payload\n"), 70000)
		if e := c.Write(ctx, kind, payload); e != nil {
			t.Fatal(e)
		}
		gotKind, got, e := c.Read(ctx)
		if e != nil || gotKind != kind || !bytes.Equal(got, payload) {
			t.Fatalf("opaque proxy changed payload: %v", e)
		}
	}
	_ = c.Close(websocket.StatusNormalClosure, "done")
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatal(reason)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.connected != 1 || !a.touched {
		t.Fatal("missing connected/release receipt")
	}
}

func TestAppProxyEndsOnIdleAndMaximumDuration(t *testing.T) {
	for _, test := range []struct {
		name      string
		idle, max time.Duration
		traffic   bool
	}{{"idle_timeout", 50 * time.Millisecond, time.Second, false}, {"max_duration", 100 * time.Millisecond, 180 * time.Millisecond, true}} {
		t.Run(test.name, func(t *testing.T) {
			backend := appBackend(t)
			a := &testAppAuthority{endpoint: backend.URL, idle: test.idle, max: test.max}
			_, server := testAppProxy(t, a)
			c := dialApp(t, server)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if test.traffic {
				for {
					if e := c.Write(ctx, websocket.MessageBinary, []byte{1, 2, 3}); e != nil {
						break
					}
					if _, _, e := c.Read(ctx); e != nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
			} else {
				if _, _, e := c.Read(ctx); e == nil {
					t.Fatal("idle session stayed open")
				}
			}
			if reason := waitAppRelease(t, a); reason != test.name {
				t.Fatalf("reason %s want %s", reason, test.name)
			}
		})
	}
}

func TestAppProxyRejectsUnauthenticatedAndOrdinaryHTTPWithoutAdmission(t *testing.T) {
	a := &testAppAuthority{}
	_, server := testAppProxy(t, a)
	for _, token := range []string{"", strings.Repeat("s", 32)} {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/apps/echo/sessions", nil)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, e := http.DefaultClient.Do(request)
		if e != nil {
			t.Fatal(e)
		}
		_ = response.Body.Close()
		// The upgrade is validated before any credential is looked at.
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("status %d want 400", response.StatusCode)
		}
	}
	if a.acquires != 0 {
		t.Fatal("invalid request consumed admission")
	}
}

func TestAppProxyShutdownClosesActiveHijackedConnections(t *testing.T) {
	backend := appBackend(t)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 5 * time.Second}
	proxy, server := testAppProxy(t, a)
	c := dialApp(t, server)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if e := proxy.Close(ctx); e != nil {
		t.Fatal(e)
	}
	if _, _, e := c.Read(ctx); websocket.CloseStatus(e) != websocket.StatusGoingAway {
		t.Fatalf("client did not receive a going-away close on shutdown: %v", e)
	}
	if reason := waitAppRelease(t, a); reason != "gateway_shutdown" {
		t.Fatal(reason)
	}
}
