package gateway

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// rerouteAuthority admits onto first; a reroute moves to next, or fails with rerouteErr.
type rerouteAuthority struct {
	testAppAuthority
	first, next string
	rerouteErr  error
	reroutes    int
	suspects    []string
	begun       int
}

func (a *rerouteAuthority) Acquire(context.Context, string, string) (appcontrol.Lease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.acquires++
	return appcontrol.Lease{SessionID: "test-session", TenantID: "tenant", App: "echo", ReplicaID: "r1:1", Endpoint: a.first, IdleTimeout: time.Minute, MaxDuration: time.Minute}, nil
}

func (a *rerouteAuthority) BeginUpstream(context.Context, appcontrol.Lease, time.Duration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.begun++
	return nil
}

func (a *rerouteAuthority) ReplicaUnreachable(_ context.Context, lease appcontrol.Lease, reason string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.suspects = append(a.suspects, lease.ReplicaID+"="+reason)
	return true, nil
}

func (a *rerouteAuthority) Reroute(_ context.Context, lease appcontrol.Lease) (appcontrol.Lease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reroutes++
	if a.rerouteErr != nil {
		return appcontrol.Lease{}, a.rerouteErr
	}
	lease.ReplicaID, lease.Endpoint = "r2:1", a.next
	return lease, nil
}

func (a *rerouteAuthority) snapshot() (reroutes int, suspects []string, begun int, releases int, reason string, touched bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reroutes, append([]string(nil), a.suspects...), a.begun, a.releases, a.reason, a.touched
}

// deadEndpoint is an address nothing listens on: a dial is refused at once.
func deadEndpoint(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr + "/echo"
}

func rerouteProxy(t *testing.T, a *rerouteAuthority) *httptest.Server {
	t.Helper()
	proxy, err := NewAppProxy(AppProxyConfig{Authority: a, Policies: []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}}, HandshakeTimeout: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = proxy.Close(ctx)
		server.Close()
	})
	return server
}

func dialProxy(server *httptest.Server) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + strings.Repeat("s", 32)}}, Subprotocols: []string{"opaque"}})
}

func TestAppProxyMovesASessionWhoseDialNeverReachedTheApp(t *testing.T) {
	a := &rerouteAuthority{first: deadEndpoint(t), next: appBackend(t).URL + "/echo"}
	server := rerouteProxy(t, a)
	conn, resp, err := dialProxy(server)
	if err != nil {
		t.Fatalf("session not moved: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	if resp.Header.Get("X-Semaphore-Session-ID") != "test-session" {
		t.Fatalf("moved session lost its ID: %q", resp.Header.Get("X-Semaphore-Session-ID"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "hi" {
		t.Fatalf("echo %q %v", data, err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	if reason := waitAppRelease(t, &a.testAppAuthority); reason != "closed" {
		t.Fatalf("release %q", reason)
	}
	reroutes, suspects, begun, _, _, _ := a.snapshot()
	if reroutes != 1 || begun != 2 || len(suspects) != 1 || suspects[0] != "r1:1="+appcontrol.SuspectUnreachable {
		t.Fatalf("reroutes=%d begun=%d suspects=%v", reroutes, begun, suspects)
	}
}

func TestAppProxyDoesNotMoveASessionTheAppRefused(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Without a worker ingress, even this header is the app's own answer.
		w.Header().Set(ingress.RefusalHeader, ingress.RefusalAppUnavailable)
		http.Error(w, "no", http.StatusForbidden)
	}))
	t.Cleanup(refusing.Close)
	a := &rerouteAuthority{first: refusing.URL + "/echo", next: appBackend(t).URL + "/echo"}
	server := rerouteProxy(t, a)
	_, resp, err := dialProxy(server)
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("want 502, got %v %v", resp, err)
	}
	if reason := waitAppRelease(t, &a.testAppAuthority); reason != "handshake_failed" {
		t.Fatalf("release %q", reason)
	}
	reroutes, suspects, _, _, _, touched := a.snapshot()
	if reroutes != 0 || len(suspects) != 0 || !touched {
		t.Fatalf("reroutes=%d suspects=%v touched=%v", reroutes, suspects, touched)
	}
}

func TestAppProxyMovesASessionAtMostOnce(t *testing.T) {
	a := &rerouteAuthority{first: deadEndpoint(t), next: deadEndpoint(t)}
	server := rerouteProxy(t, a)
	_, resp, err := dialProxy(server)
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("want 502, got %v %v", resp, err)
	}
	// No session ID: the client may retry safely as a new session (ADR-095).
	if id := resp.Header.Get("X-Semaphore-Session-ID"); id != "" {
		t.Fatalf("refusal carried session %q", id)
	}
	if reason := waitAppRelease(t, &a.testAppAuthority); reason != "handshake_failed" {
		t.Fatalf("release %q", reason)
	}
	reroutes, suspects, begun, releases, _, _ := a.snapshot()
	if reroutes != 1 || begun != 2 || releases != 1 || len(suspects) != 2 || suspects[1] != "r2:1="+appcontrol.SuspectUnreachable {
		t.Fatalf("reroutes=%d begun=%d releases=%d suspects=%v", reroutes, begun, releases, suspects)
	}
}

func TestAppProxyAnswers502WhenNoOtherReplicaIsFree(t *testing.T) {
	a := &rerouteAuthority{first: deadEndpoint(t), rerouteErr: appcontrol.ErrCapacity}
	server := rerouteProxy(t, a)
	_, resp, err := dialProxy(server)
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("want 502, got %v %v", resp, err)
	}
	if reason := waitAppRelease(t, &a.testAppAuthority); reason != "handshake_failed" {
		t.Fatalf("release %q", reason)
	}
	if reroutes, suspects, _, _, _, _ := a.snapshot(); reroutes != 1 || len(suspects) != 1 {
		t.Fatalf("reroutes=%d suspects=%v", reroutes, suspects)
	}
}

func TestAppProxyRerouteEligibility(t *testing.T) {
	a := &rerouteAuthority{next: "http://127.0.0.1:1/echo"}
	proxy, err := NewAppProxy(AppProxyConfig{Authority: a, Policies: []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}}})
	if err != nil {
		t.Fatal(err)
	}
	unreachable := &upstreamFailure{status: http.StatusBadGateway, suspect: appcontrol.SuspectUnreachable}
	session := appRoute{kind: routeSessions, app: "echo"}
	lease := appcontrol.Lease{SessionID: "s", ReplicaID: "r1:1"}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name    string
		ctx     context.Context
		budget  time.Duration
		route   appRoute
		lease   appcontrol.Lease
		failure *upstreamFailure
		already bool
		want    bool
	}{
		{"new session, dial never reached the app", context.Background(), 10 * time.Second, session, lease, unreachable, false, true},
		{"already moved", context.Background(), 10 * time.Second, session, lease, unreachable, true, false},
		{"app answered", context.Background(), 10 * time.Second, session, lease, &upstreamFailure{status: http.StatusBadGateway}, false, false},
		{"authority failure", context.Background(), 10 * time.Second, session, lease, &upstreamFailure{status: http.StatusServiceUnavailable, stage: setupStageAuthority}, false, false},
		{"resident session", context.Background(), 10 * time.Second, session, appcontrol.Lease{SessionID: "s", AttachmentEpoch: 1}, unreachable, false, false},
		{"resident resume", context.Background(), 10 * time.Second, appRoute{kind: routeResidentResume, app: "echo", session: "s"}, lease, unreachable, false, false},
		{"webrtc signaling", context.Background(), 10 * time.Second, appRoute{kind: routeWebRTCSignaling, app: "echo", session: "s"}, lease, unreachable, false, false},
		{"client gone or session ended", cancelled, 10 * time.Second, session, lease, unreachable, false, false},
		{"too little handshake time left", context.Background(), 2 * time.Second, session, lease, unreachable, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a.mu.Lock()
			a.reroutes = 0
			a.mu.Unlock()
			admit, done := context.WithTimeout(context.Background(), c.budget)
			defer done()
			_, moved := proxy.reroute(c.ctx, admit, c.route, c.lease, c.failure, c.already)
			reroutes, _, _, _, _, _ := a.snapshot()
			if moved != c.want || (reroutes == 1) != c.want {
				t.Fatalf("moved=%v reroutes=%d, want %v", moved, reroutes, c.want)
			}
		})
	}
}

func TestDialSuspectNamesOnlyFailuresThatNeverReachedTheApp(t *testing.T) {
	bound := appcontrol.Lease{Ingress: &appcontrol.IngressTarget{Identity: "id", Replica: "r1", Generation: 1}}
	plain := appcontrol.Lease{ReplicaID: "r1:1"}
	refused := func(code string) *http.Response {
		r := &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{}}
		if code != "" {
			r.Header.Set(ingress.RefusalHeader, code)
		}
		return r
	}
	live := context.Background()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	gone, cancelGone := context.WithCancel(context.Background())
	cancelGone()
	cases := []struct {
		name        string
		dial, admit context.Context
		lease       appcontrol.Lease
		response    *http.Response
		dialTimeout time.Duration
		want        string
	}{
		{"refused connection", live, live, plain, nil, 10 * time.Second, appcontrol.SuspectUnreachable},
		{"dial timed out", expired, live, bound, nil, 10 * time.Second, appcontrol.SuspectTimeout},
		{"dial cut short by a nearly spent deadline", expired, expired, bound, nil, time.Second, ""},
		{"client left", gone, gone, bound, nil, 10 * time.Second, ""},
		{"ingress: app container down", live, live, bound, refused(ingress.RefusalAppUnavailable), 10 * time.Second, appcontrol.SuspectAppUnavailable},
		{"ingress: generation not serving", live, live, bound, refused(ingress.RefusalNotServing), 10 * time.Second, appcontrol.SuspectNotServing},
		{"ingress: unknown code", live, live, bound, refused("other"), 10 * time.Second, ""},
		{"the app answered through the ingress", live, live, bound, refused(""), 10 * time.Second, ""},
		{"an unbound app set the header itself", live, live, plain, refused(ingress.RefusalAppUnavailable), 10 * time.Second, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := dialSuspect(c.dial, c.admit, c.lease, c.response, c.dialTimeout); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
