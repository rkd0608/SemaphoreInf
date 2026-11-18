package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

var (
	testKey   = strings.Repeat("s", 32)
	testGrant = appcontrol.SessionGrantPrefix + strings.Repeat("a1", 32)
)

// grantAuthority records redeemed grants and reserves through the shared test authority.
type grantAuthority struct {
	*testAppAuthority
	mu     sync.Mutex
	grants []string
}

func (g *grantAuthority) AcquireGrant(ctx context.Context, token, app string) (appcontrol.Lease, error) {
	g.mu.Lock()
	g.grants = append(g.grants, token)
	g.mu.Unlock()
	return g.Acquire(ctx, "", app)
}

// observation is what the app saw: the upgrade request and how its connection ended.
type observation struct {
	header http.Header
	query  string
	ended  chan error
}

// recordingBackend echoes by default. ?mode=close sends three messages then closes with
// 4002 "app-done"; ?mode=drop drops the TCP connection after the first message.
func recordingBackend(t *testing.T) (*httptest.Server, chan *observation) {
	t.Helper()
	seen := make(chan *observation, 4)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o := &observation{header: r.Header.Clone(), query: r.URL.RawQuery, ended: make(chan error, 1)}
		seen <- o
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"opaque"}})
		if err != nil {
			o.ended <- err
			return
		}
		defer func() { _ = c.CloseNow() }()
		c.SetReadLimit(8 << 20)
		ctx := context.Background()
		switch r.URL.Query().Get("mode") {
		case "close":
			for _, m := range []string{"m0", "m1", "m2"} {
				if err := c.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
					o.ended <- err
					return
				}
			}
			o.ended <- c.Close(4002, "app-done")
			return
		case "drop":
			_, _, err := c.Read(ctx)
			_ = c.CloseNow()
			o.ended <- err
			return
		}
		for {
			kind, data, err := c.Read(ctx)
			if err != nil {
				o.ended <- err
				return
			}
			if err := c.Write(ctx, kind, data); err != nil {
				o.ended <- err
				return
			}
		}
	}))
	t.Cleanup(backend.Close)
	return backend, seen
}

func handshakeProxy(t *testing.T, a *testAppAuthority, configure func(*AppProxyConfig)) (*grantAuthority, *httptest.Server) {
	t.Helper()
	g := &grantAuthority{testAppAuthority: a}
	cfg := AppProxyConfig{
		Authority: a, GrantAuthority: g, MaxMessageBytes: 1 << 20, CloseHandshakeTimeout: 300 * time.Millisecond,
		Policies: []AppPolicy{{TenantID: "tenant", Token: testKey, Apps: []string{"echo"}}},
	}
	if configure != nil {
		configure(&cfg)
	}
	proxy, err := NewAppProxy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := proxy.Close(ctx); err != nil {
			t.Error(err)
		}
		server.Close()
	})
	return g, server
}

func upgradeRequest(t *testing.T, server *httptest.Server, query string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, server.URL+"/v1/apps/echo/sessions"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	return r
}

func TestAppHandshakeRefusalsNeverReachAdmission(t *testing.T) {
	a := &testAppAuthority{}
	g, server := handshakeProxy(t, a, nil)
	host := strings.TrimPrefix(server.URL, "http://")
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testKey) }
	browser := func(protocols string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Origin", "http://"+host)
			r.Header.Set("Sec-WebSocket-Protocol", protocols)
		}
	}
	many := strings.TrimSuffix(strings.Repeat("p,", maxOfferedSubprotocols+1), ",")
	for _, c := range []struct {
		name   string
		query  string
		edit   func(*http.Request)
		status int
	}{
		{"no credential", "", func(*http.Request) {}, http.StatusUnauthorized},
		{"non-bearer scheme", "", func(r *http.Request) { r.Header.Set("Authorization", "Basic "+testKey) }, http.StatusUnauthorized},
		{"two authorization headers", "", func(r *http.Request) {
			r.Header["Authorization"] = []string{"Bearer " + testKey, "Bearer " + testGrant}
		}, http.StatusBadRequest},
		{"bearer and browser carrier", "", func(r *http.Request) { bearer(r); browser("sema-grant." + testGrant)(r) }, http.StatusBadRequest},
		{"case-folded reserved element", "", browser("Sema-Grant." + testGrant), http.StatusBadRequest},
		{"other reserved element", "", func(r *http.Request) { bearer(r); r.Header.Set("Sec-WebSocket-Protocol", "SEMA-trace") }, http.StatusBadRequest},
		{"two grant elements", "", browser("sema-grant." + testGrant + ", sema-grant." + testGrant), http.StatusBadRequest},
		{"api key in browser carrier", "", browser("sema-grant." + testKey), http.StatusBadRequest},
		{"too many subprotocols", "", func(r *http.Request) { bearer(r); r.Header.Set("Sec-WebSocket-Protocol", many) }, http.StatusBadRequest},
		{"oversized subprotocol", "", func(r *http.Request) {
			bearer(r)
			r.Header.Set("Sec-WebSocket-Protocol", strings.Repeat("x", maxSubprotocolBytes+1))
		}, http.StatusBadRequest},
		{"invalid subprotocol", "", func(r *http.Request) { bearer(r); r.Header.Set("Sec-WebSocket-Protocol", "a/b") }, http.StatusBadRequest},
		{"credential inside app subprotocol", "", func(r *http.Request) { bearer(r); r.Header.Set("Sec-WebSocket-Protocol", "x"+testKey) }, http.StatusBadRequest},
		{"browser carrier without origin", "", func(r *http.Request) { r.Header.Set("Sec-WebSocket-Protocol", "sema-grant."+testGrant) }, http.StatusForbidden},
		{"foreign origin for header client", "", func(r *http.Request) { bearer(r); r.Header.Set("Origin", "https://evil.test") }, http.StatusForbidden},
		{"null origin", "", func(r *http.Request) { bearer(r); r.Header.Set("Origin", "null") }, http.StatusForbidden},
		{"two origins", "", func(r *http.Request) { bearer(r); r.Header["Origin"] = []string{"http://" + host, "http://" + host} }, http.StatusForbidden},
		{"origin with path", "", func(r *http.Request) { bearer(r); r.Header.Set("Origin", "http://"+host+"/") }, http.StatusForbidden},
		{"reserved query name", "?Access_Token=x", bearer, http.StatusBadRequest},
		{"key in query", "?k=" + testKey, bearer, http.StatusBadRequest},
		{"escaped grant in query", "?k=" + strings.Replace(testGrant, "sg_", "%73g_", 1), func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+testGrant)
		}, http.StatusBadRequest},
		{"malformed key", "", func(r *http.Request) { bearer(r); r.Header.Set("Sec-WebSocket-Key", "short") }, http.StatusBadRequest},
		{"wrong version", "", func(r *http.Request) { bearer(r); r.Header.Set("Sec-WebSocket-Version", "8") }, http.StatusBadRequest},
		{"missing connection upgrade", "", func(r *http.Request) { bearer(r); r.Header.Set("Connection", "keep-alive") }, http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := upgradeRequest(t, server, c.query)
			c.edit(r)
			res, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != c.status {
				t.Fatalf("status %d want %d", res.StatusCode, c.status)
			}
		})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if a.acquires != 0 || len(g.grants) != 0 {
		t.Fatalf("a refused handshake reached admission: %d acquires, %d grants", a.acquires, len(g.grants))
	}
}

func TestAppProxyRefusesInvalidAllowedOriginsAndBounds(t *testing.T) {
	for _, origins := range [][]string{{"https://app.test/"}, {"HTTPS://app.test"}, {"*"}, {"app.test"}, {"https://u@app.test"}, {"ws://app.test"}} {
		if _, err := NewAppProxy(AppProxyConfig{Authority: &testAppAuthority{}, Authenticator: staticAuthenticator{}, AllowedOrigins: origins}); err == nil {
			t.Fatalf("accepted allowed origins %q", origins)
		}
	}
	for _, cfg := range []AppProxyConfig{{HandshakeTimeout: time.Millisecond}, {HandshakeTimeout: 2 * time.Minute}, {CloseHandshakeTimeout: time.Microsecond}} {
		cfg.Authority, cfg.Authenticator = &testAppAuthority{}, staticAuthenticator{}
		if _, err := NewAppProxy(cfg); err == nil {
			t.Fatalf("accepted unbounded timeouts %+v", cfg)
		}
	}
}

type staticAuthenticator struct{}

func (staticAuthenticator) Authenticate(context.Context, string) (string, error) {
	return "", errors.New("unused")
}

func dialThrough(ctx context.Context, server *httptest.Server, query string, header http.Header, protocols ...string) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions"+query,
		&websocket.DialOptions{HTTPHeader: header, Subprotocols: protocols})
}

func TestAppProxyBrowserGrantFromAllowedOriginReachesAppWithoutCredential(t *testing.T) {
	backend, seen := recordingBackend(t)
	a := &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}
	g, server := handshakeProxy(t, a, func(c *AppProxyConfig) { c.AllowedOrigins = []string{"http://app.test"} })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if _, res, err := dialThrough(ctx, server, "", http.Header{"Origin": {"http://evil.test"}}, "sema-grant."+testGrant, "opaque"); err == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign browser origin admitted: %v", err)
	}
	c, _, err := dialThrough(ctx, server, "?room=7", http.Header{"Origin": {"http://app.test"}}, "sema-grant."+testGrant, "opaque", "other")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	if c.Subprotocol() != "opaque" {
		t.Fatalf("app subprotocol not negotiated: %q", c.Subprotocol())
	}
	o := <-seen
	if o.header.Get("Authorization") != "" || o.header.Get("Cookie") != "" || o.header.Get("Origin") != "" ||
		strings.Contains(strings.ToLower(strings.Join(o.header.Values("Sec-WebSocket-Protocol"), ",")), "sema-") ||
		strings.Contains(o.query, "sg_") {
		t.Fatalf("platform credential reached the app: %v %q", o.header, o.query)
	}
	if got := o.header.Get("Sec-WebSocket-Protocol"); got != "opaque,other" || o.query != "room=7" {
		t.Fatalf("app offer or query changed: %q %q", got, o.query)
	}
	// A browser that offers only the reserved element still gets a selected subprotocol, as
	// browsers require, while the app sees no offer at all.
	second := strings.Replace(testGrant, "a1", "b2", 1)
	bare, _, err := dialThrough(ctx, server, "", http.Header{"Origin": {"http://app.test"}}, "sema-grant."+second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bare.CloseNow() }()
	if bare.Subprotocol() != "sema-grant."+second {
		t.Fatalf("browser carrier without app selection got %q", bare.Subprotocol())
	}
	if o := <-seen; len(o.header.Values("Sec-WebSocket-Protocol")) != 0 {
		t.Fatalf("reserved element offered to the app: %v", o.header.Values("Sec-WebSocket-Protocol"))
	}
	// A header client with no app selection gets none.
	header, _, err := dialThrough(ctx, server, "", http.Header{"Authorization": {"Bearer " + testKey}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = header.CloseNow() }()
	if header.Subprotocol() != "" {
		t.Fatalf("header client got %q", header.Subprotocol())
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.grants) != 2 || g.grants[0] != testGrant || g.grants[1] != second {
		t.Fatalf("grants not redeemed exactly once each: %v", g.grants)
	}
}

func TestAppProxyForwardsCloseCodesBothWays(t *testing.T) {
	bearer := http.Header{"Authorization": {"Bearer " + testKey}}
	t.Run("client close reaches app", func(t *testing.T) {
		for _, c := range []struct {
			code   websocket.StatusCode
			text   string
			reason string
		}{
			{websocket.StatusNormalClosure, "bye", "closed"},
			{4001, "client-bye", "client_disconnected"},
			{websocket.StatusNoStatusRcvd, "", "client_disconnected"},
		} {
			t.Run(c.reason+"_"+c.code.String(), func(t *testing.T) {
				backend, seen := recordingBackend(t)
				a := &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}
				_, server := handshakeProxy(t, a, nil)
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				conn, _, err := dialThrough(ctx, server, "", bearer, "opaque")
				if err != nil {
					t.Fatal(err)
				}
				o := <-seen
				started := time.Now()
				if err := conn.Close(c.code, c.text); err != nil {
					t.Fatalf("client close %d: %v", c.code, err)
				}
				got := <-o.ended
				var closeErr websocket.CloseError
				if !errors.As(got, &closeErr) || closeErr.Code != c.code || closeErr.Reason != c.text {
					t.Fatalf("app saw %v, want close %d %q", got, c.code, c.text)
				}
				if reason := waitAppRelease(t, a); reason != c.reason {
					t.Fatalf("release reason %q want %q", reason, c.reason)
				}
				if elapsed := time.Since(started); elapsed > time.Second {
					t.Fatalf("close forwarding took %v", elapsed)
				}
			})
		}
	})
	t.Run("app close reaches client after its messages", func(t *testing.T) {
		backend, _ := recordingBackend(t)
		a := &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}
		_, server := handshakeProxy(t, a, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		conn, _, err := dialThrough(ctx, server, "?mode=close", bearer, "opaque")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.CloseNow() }()
		for _, want := range []string{"m0", "m1", "m2"} {
			if _, data, err := conn.Read(ctx); err != nil || string(data) != want {
				t.Fatalf("message %q lost before close: %q %v", want, data, err)
			}
		}
		_, _, err = conn.Read(ctx)
		var closeErr websocket.CloseError
		if !errors.As(err, &closeErr) || closeErr.Code != 4002 || closeErr.Reason != "app-done" {
			t.Fatalf("client saw %v, want close 4002 app-done", err)
		}
		if reason := waitAppRelease(t, a); reason != "upstream_disconnected" {
			t.Fatal(reason)
		}
	})
	t.Run("lost app is reported to the client as 1014", func(t *testing.T) {
		backend, _ := recordingBackend(t)
		a := &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}
		_, server := handshakeProxy(t, a, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		conn, _, err := dialThrough(ctx, server, "?mode=drop", bearer, "opaque")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.CloseNow() }()
		if err := conn.Write(ctx, websocket.MessageBinary, []byte{1}); err != nil {
			t.Fatal(err)
		}
		_, _, err = conn.Read(ctx)
		if websocket.CloseStatus(err) != websocket.StatusBadGateway {
			t.Fatalf("client saw %v, want 1014", err)
		}
		if reason := waitAppRelease(t, a); reason != "upstream_disconnected" {
			t.Fatal(reason)
		}
	})
	t.Run("lost client is reported to the app as 1001", func(t *testing.T) {
		backend, seen := recordingBackend(t)
		a := &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}
		_, server := handshakeProxy(t, a, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		conn, _, err := dialThrough(ctx, server, "", bearer, "opaque")
		if err != nil {
			t.Fatal(err)
		}
		o := <-seen
		_ = conn.CloseNow()
		got := <-o.ended
		if websocket.CloseStatus(got) != websocket.StatusGoingAway {
			t.Fatalf("app saw %v, want 1001", got)
		}
		if reason := waitAppRelease(t, a); reason != "client_disconnected" {
			t.Fatal(reason)
		}
	})
}

func TestAppProxyPlatformEndsSendReasonedCloses(t *testing.T) {
	backend, seen := recordingBackend(t)
	a := &testAppAuthority{endpoint: backend.URL, idle: 100 * time.Millisecond, max: 5 * time.Second}
	_, server := handshakeProxy(t, a, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn, _, err := dialThrough(ctx, server, "", http.Header{"Authorization": {"Bearer " + testKey}}, "opaque")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	o := <-seen
	_, _, err = conn.Read(ctx)
	var closeErr websocket.CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != websocket.StatusPolicyViolation || closeErr.Reason != "idle_timeout" {
		t.Fatalf("client saw %v, want 1008 idle_timeout", err)
	}
	if got := <-o.ended; !errors.As(got, &closeErr) || closeErr.Code != websocket.StatusGoingAway || closeErr.Reason != "idle_timeout" {
		t.Fatalf("app saw %v, want 1001 idle_timeout", got)
	}
	if reason := waitAppRelease(t, a); reason != "idle_timeout" {
		t.Fatal(reason)
	}
}

func TestAppProxyReadLimitEndsSessionOnBothSides(t *testing.T) {
	backend, seen := recordingBackend(t)
	a := &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}
	_, server := handshakeProxy(t, a, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn, _, err := dialThrough(ctx, server, "", http.Header{"Authorization": {"Bearer " + testKey}}, "opaque")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	o := <-seen
	_ = conn.Write(ctx, websocket.MessageBinary, make([]byte, 2<<20))
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
		t.Fatalf("client saw %v, want 1009", err)
	}
	if got := <-o.ended; websocket.CloseStatus(got) != websocket.StatusGoingAway {
		t.Fatalf("app saw %v, want 1001", got)
	}
	if reason := waitAppRelease(t, a); reason != "client_disconnected" {
		t.Fatal(reason)
	}
}

// blockingAuthority never admits; only an admission bound can end Acquire.
type blockingAuthority struct{ testAppAuthority }

func (b *blockingAuthority) Acquire(ctx context.Context, _, _ string) (appcontrol.Lease, error) {
	<-ctx.Done()
	return appcontrol.Lease{}, ctx.Err()
}

// ADR-090: the handshake timeout no longer bounds admission. An authority that admits after
// it has passed still gets its session served.
func TestAppProxyAdmissionMayOutlastTheHandshakeTimeout(t *testing.T) {
	_, ok := lateAdmission(t, 0)
	if !ok {
		t.Fatal("admission was cut off by the handshake timeout")
	}
}

// lateAdmission admits 1.5 s after the request, with a 1 s handshake timeout.
func lateAdmission(t *testing.T, admissionTimeout time.Duration) (time.Duration, bool) {
	t.Helper()
	late := &lateAuthority{delay: 1500 * time.Millisecond}
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority: late, HandshakeTimeout: time.Second, AdmissionTimeout: admissionTimeout,
		Policies: []AppPolicy{{TenantID: "tenant", Token: testKey, Apps: []string{"echo"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	started := time.Now()
	r := upgradeRequest(t, server, "")
	r.Header.Set("Authorization", "Bearer "+testKey)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return time.Since(started), late.admitted.Load()
}

// lateAuthority reports whether Acquire ran to its delay, then refuses with capacity, so the
// test needs no upstream app.
type lateAuthority struct {
	testAppAuthority
	delay    time.Duration
	admitted atomic.Bool
}

func (l *lateAuthority) Acquire(ctx context.Context, _, _ string) (appcontrol.Lease, error) {
	select {
	case <-ctx.Done():
		return appcontrol.Lease{}, ctx.Err()
	case <-time.After(l.delay):
		l.admitted.Store(true)
		return appcontrol.Lease{}, appcontrol.ErrCapacity
	}
}

func TestAppProxyAdmissionTimeoutBoundsAdmission(t *testing.T) {
	b := &blockingAuthority{}
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority: b, HandshakeTimeout: time.Second, AdmissionTimeout: time.Second,
		Policies: []AppPolicy{{TenantID: "tenant", Token: testKey, Apps: []string{"echo"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	started := time.Now()
	r := upgradeRequest(t, server, "")
	r.Header.Set("Authorization", "Bearer "+testKey)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if elapsed := time.Since(started); res.StatusCode != http.StatusServiceUnavailable || elapsed > 3*time.Second {
		t.Fatalf("admission not bounded: %d after %v", res.StatusCode, elapsed)
	}
	if b.releases != 0 {
		t.Fatal("an unadmitted session was released")
	}
}
