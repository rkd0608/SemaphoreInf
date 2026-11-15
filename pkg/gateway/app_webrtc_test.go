package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

var (
	testTicket  = appcontrol.AttachTicketPrefix + strings.Repeat("c3", 32)
	testSession = strings.Repeat("5e", 16)
	signalPath  = "/v1/apps/echo/webrtc-sessions/" + testSession + "/signaling"
)

// webrtcAuthority records WebRTC admissions and attachments; attachment reserves through the
// shared test authority so Connected and Release are observable.
type webrtcAuthority struct {
	*testAppAuthority
	mu                   sync.Mutex
	creates              []string
	attaches             [][3]string
	createErr, attachErr error
	ice                  appcontrol.ICEConfiguration
}

func (w *webrtcAuthority) CreateWebRTCSession(_ context.Context, grant, app string) (appcontrol.WebRTCSession, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.creates = append(w.creates, grant+"|"+app)
	if w.createErr != nil {
		return appcontrol.WebRTCSession{}, w.createErr
	}
	return appcontrol.WebRTCSession{
		SessionID: testSession, AttachTicket: testTicket, ICE: w.ice, MaxDuration: 90 * time.Second,
		AttachExpiresAt: time.Date(2026, 11, 14, 12, 0, 30, 0, time.UTC),
	}, nil
}

func (w *webrtcAuthority) AttachWebRTC(ctx context.Context, ticket, app, session string) (appcontrol.Lease, error) {
	w.mu.Lock()
	w.attaches = append(w.attaches, [3]string{ticket, app, session})
	err := w.attachErr
	w.mu.Unlock()
	if err != nil {
		return appcontrol.Lease{}, err
	}
	return w.Acquire(ctx, "", app)
}

func (w *webrtcAuthority) counts() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.creates), len(w.attaches)
}

func webrtcProxy(t *testing.T, w *webrtcAuthority) *httptest.Server {
	t.Helper()
	_, server := handshakeProxy(t, w.testAppAuthority, func(c *AppProxyConfig) {
		c.WebRTC = w
		c.AllowedOrigins = []string{"http://app.test"}
	})
	return server
}

func createRequest(t *testing.T, server *httptest.Server, body string, header http.Header) *http.Response {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, server.URL+"/v1/apps/echo/webrtc-sessions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		r.Header[name] = values
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func bearer(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }

func TestWebRTCCreateReturnsTheAttachContract(t *testing.T) {
	w := &webrtcAuthority{testAppAuthority: &testAppAuthority{}, ice: appcontrol.ICEConfiguration{
		ICETransportPolicy: "relay",
		ICEServers:         []appcontrol.ICEServer{{URLs: []string{"turn:relay.test:3478"}, Username: "u", Credential: "c"}},
	}}
	server := webrtcProxy(t, w)
	for _, body := range []string{"", "{}"} {
		res := createRequest(t, server, body, bearer(testGrant))
		if res.StatusCode != http.StatusCreated {
			data, _ := io.ReadAll(res.Body)
			t.Fatalf("create with body %q: %d %s", body, res.StatusCode, data)
		}
		if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json" ||
			res.Header.Get("X-Semaphore-Session-ID") != testSession {
			t.Fatalf("response headers %v", res.Header)
		}
		var got map[string]any
		if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		ice, _ := json.Marshal(got["ice_configuration"])
		if got["session_id"] != testSession || got["attach_ticket"] != testTicket || got["signaling_url"] != signalPath ||
			got["attach_expires_at"] != "2026-11-14T12:00:30Z" || got["max_duration_s"] != float64(90) ||
			string(ice) != `{"iceServers":[{"credential":"c","urls":["turn:relay.test:3478"],"username":"u"}],"iceTransportPolicy":"relay"}` ||
			len(got) != 6 {
			t.Fatalf("create response %v", got)
		}
	}
	if w.creates[0] != testGrant+"|echo" {
		t.Fatalf("grant not redeemed for the app: %v", w.creates)
	}
}

func TestWebRTCCreateRefusalsNeverReachAdmission(t *testing.T) {
	w := &webrtcAuthority{testAppAuthority: &testAppAuthority{}}
	server := webrtcProxy(t, w)
	for name, c := range map[string]struct {
		method, path, body string
		header             http.Header
		want               int
	}{
		"no credential":      {header: http.Header{}, want: http.StatusUnauthorized},
		"api key":            {header: bearer(testKey), want: http.StatusUnauthorized},
		"ticket as grant":    {header: bearer(testTicket), want: http.StatusUnauthorized},
		"two authorizations": {header: http.Header{"Authorization": {"Bearer " + testGrant, "Bearer " + testGrant}}, want: http.StatusBadRequest},
		"foreign origin":     {header: http.Header{"Authorization": {"Bearer " + testGrant}, "Origin": {"http://evil.test"}}, want: http.StatusForbidden},
		"query":              {path: "/v1/apps/echo/webrtc-sessions?x=1", header: bearer(testGrant), want: http.StatusBadRequest},
		"unknown field":      {body: `{"ice":true}`, header: bearer(testGrant), want: http.StatusBadRequest},
		"not json":           {body: `ice`, header: bearer(testGrant), want: http.StatusBadRequest},
		"oversized body":     {body: "{" + strings.Repeat(" ", 2048) + "}", header: bearer(testGrant), want: http.StatusRequestEntityTooLarge},
		"get":                {method: http.MethodGet, header: bearer(testGrant), want: http.StatusMethodNotAllowed},
		"nested app path":    {path: "/v1/apps/a/b/webrtc-sessions", header: bearer(testGrant), want: http.StatusNotFound},
	} {
		method, path := c.method, c.path
		if method == "" {
			method = http.MethodPost
		}
		if path == "" {
			path = "/v1/apps/echo/webrtc-sessions"
		}
		r, err := http.NewRequest(method, server.URL+path, strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c.header {
			r.Header[k] = v
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != c.want {
			t.Fatalf("%s: status %d, want %d", name, res.StatusCode, c.want)
		}
	}
	if creates, attaches := w.counts(); creates != 0 || attaches != 0 {
		t.Fatalf("refused requests reached admission: %d %d", creates, attaches)
	}
}

func TestWebRTCCreateMapsAdmissionOutcomes(t *testing.T) {
	for _, c := range []struct {
		err   error
		want  int
		retry bool
	}{
		{appcontrol.ErrSessionGrant, http.StatusUnauthorized, false},
		{appcontrol.ErrWrongTransport, http.StatusConflict, false},
		{appcontrol.ErrUnknownApp, http.StatusNotFound, false},
		{appcontrol.ErrSessionQuota, http.StatusTooManyRequests, true},
		{appcontrol.ErrCapacity, http.StatusServiceUnavailable, true},
		{errors.Join(appcontrol.ErrRelayUnavailable, errors.New("pool")), http.StatusServiceUnavailable, true},
		{appcontrol.ErrAppPaused, http.StatusServiceUnavailable, true},
	} {
		w := &webrtcAuthority{testAppAuthority: &testAppAuthority{}, createErr: c.err}
		res := createRequest(t, webrtcProxy(t, w), "", bearer(testGrant))
		if res.StatusCode != c.want || (res.Header.Get("Retry-After") != "") != c.retry {
			t.Fatalf("%v: status %d retry %q", c.err, res.StatusCode, res.Header.Get("Retry-After"))
		}
	}
}

// Browsers send a preflight for the Authorization header. Only configured origins pass, and
// no cookie or credential mode is ever allowed.
func TestWebRTCCreateCORS(t *testing.T) {
	w := &webrtcAuthority{testAppAuthority: &testAppAuthority{}}
	server := webrtcProxy(t, w)
	preflight := func(origin, method string) *http.Response {
		r, err := http.NewRequest(http.MethodOptions, server.URL+"/v1/apps/echo/webrtc-sessions", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("Access-Control-Request-Method", method)
		r.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res
	}
	res := preflight("http://app.test", http.MethodPost)
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != "http://app.test" ||
		res.Header.Get("Access-Control-Allow-Methods") != "POST" ||
		res.Header.Get("Access-Control-Allow-Headers") != "Authorization, Content-Type" ||
		res.Header.Get("Access-Control-Allow-Credentials") != "" || res.Header.Get("Vary") != "Origin" {
		t.Fatalf("allowed preflight: %d %v", res.StatusCode, res.Header)
	}
	if res := preflight("http://evil.test", http.MethodPost); res.StatusCode != http.StatusForbidden || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("foreign preflight: %d %v", res.StatusCode, res.Header)
	}
	if res := preflight("http://app.test", http.MethodDelete); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("preflight for another method: %d", res.StatusCode)
	}
	header := bearer(testGrant)
	header.Set("Origin", "http://app.test")
	if res := createRequest(t, server, "", header); res.StatusCode != http.StatusCreated ||
		res.Header.Get("Access-Control-Allow-Origin") != "http://app.test" || res.Header.Get("Vary") != "Origin" {
		t.Fatalf("allowed cross-origin create: %d %v", res.StatusCode, res.Header)
	}
	if creates, _ := w.counts(); creates != 1 {
		t.Fatalf("preflights reached admission: %d creates", creates)
	}
}

func signalingDial(ctx context.Context, server *httptest.Server, path string, header http.Header, protocols ...string) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+path,
		&websocket.DialOptions{HTTPHeader: header, Subprotocols: protocols})
}

func TestWebRTCSignalingAttachesWithTheTicketOnly(t *testing.T) {
	backend, seen := recordingBackend(t)
	w := &webrtcAuthority{testAppAuthority: &testAppAuthority{endpoint: backend.URL, idle: 2 * time.Second, max: 5 * time.Second}}
	server := webrtcProxy(t, w)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	browser := http.Header{"Origin": {"http://app.test"}}
	for name, c := range map[string]struct {
		path      string
		header    http.Header
		protocols []string
		want      int
	}{
		"grant on signaling":       {signalPath, browser, []string{"sema-grant." + testGrant}, http.StatusUnauthorized},
		"api key on signaling":     {signalPath, bearer(testKey), nil, http.StatusUnauthorized},
		"ticket on sessions":       {"/v1/apps/echo/sessions", browser, []string{"sema-attach." + testTicket}, http.StatusUnauthorized},
		"bearer ticket on session": {"/v1/apps/echo/sessions", bearer(testTicket), nil, http.StatusUnauthorized},
		"mixed carriers":           {signalPath, bearer(testTicket), []string{"sema-attach." + testTicket}, http.StatusBadRequest},
		"two tickets":              {signalPath, browser, []string{"sema-attach." + testTicket, "sema-attach." + testTicket}, http.StatusBadRequest},
		"grant prefix mismatch":    {signalPath, browser, []string{"sema-attach." + testGrant}, http.StatusBadRequest},
		"ticket in query":          {signalPath + "?t=" + testTicket, browser, []string{"sema-attach." + testTicket}, http.StatusBadRequest},
		"foreign origin":           {signalPath, http.Header{"Origin": {"http://evil.test"}}, []string{"sema-attach." + testTicket}, http.StatusForbidden},
		"short session id":         {"/v1/apps/echo/webrtc-sessions/abc/signaling", browser, []string{"sema-attach." + testTicket}, http.StatusNotFound},
		"extra path":               {signalPath + "/more", browser, []string{"sema-attach." + testTicket}, http.StatusNotFound},
	} {
		conn, res, err := signalingDial(ctx, server, c.path, c.header, c.protocols...)
		if err == nil {
			_ = conn.CloseNow()
		}
		if res == nil || res.StatusCode != c.want {
			status := 0
			if res != nil {
				status = res.StatusCode
			}
			t.Fatalf("%s: status %d, want %d (%v)", name, status, c.want, err)
		}
	}
	if _, attaches := w.counts(); attaches != 0 || w.acquires != 0 {
		t.Fatalf("refused signaling reached attachment: attaches=%d acquires=%d", attaches, w.acquires)
	}

	conn, _, err := signalingDial(ctx, server, signalPath+"?room=7", browser, "sema-attach."+testTicket, "opaque")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if conn.Subprotocol() != "opaque" {
		t.Fatalf("app subprotocol not negotiated: %q", conn.Subprotocol())
	}
	o := <-seen
	if strings.Contains(strings.ToLower(strings.Join(o.header.Values("Sec-WebSocket-Protocol"), ",")), "sema-") ||
		o.header.Get("Authorization") != "" || o.header.Get("Origin") != "" || o.query != "room=7" {
		t.Fatalf("attach credential reached the app: %v %q", o.header, o.query)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte("offer")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "offer" {
		t.Fatalf("signaling relay: %q %v", data, err)
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	if reason := waitAppRelease(t, w.testAppAuthority); reason != "closed" {
		t.Fatalf("release reason %q", reason)
	}
	w.mu.Lock()
	got := w.attaches
	w.mu.Unlock()
	if len(got) != 1 || got[0] != [3]string{testTicket, "echo", testSession} || w.connected != 1 {
		t.Fatalf("attachment %v connected=%d", got, w.connected)
	}

	// A browser offering only the reserved element gets it back as the selected subprotocol.
	bare, _, err := signalingDial(ctx, server, signalPath, browser, "sema-attach."+testTicket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bare.CloseNow() }()
	if bare.Subprotocol() != "sema-attach."+testTicket {
		t.Fatalf("browser carrier without app selection got %q", bare.Subprotocol())
	}
}

func TestWebRTCSignalingRefusedTicketIsUnauthorized(t *testing.T) {
	w := &webrtcAuthority{testAppAuthority: &testAppAuthority{}, attachErr: appcontrol.ErrSessionGrant}
	server := webrtcProxy(t, w)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, res, err := signalingDial(ctx, server, signalPath, bearer(testTicket))
	if err == nil {
		_ = conn.CloseNow()
	}
	if res == nil || res.StatusCode != http.StatusUnauthorized || w.acquires != 0 {
		t.Fatalf("refused ticket: %v %v", res, err)
	}
}

// Without a WebRTC authority the routes do not exist.
func TestWebRTCRoutesNeedTheirAuthority(t *testing.T) {
	_, server := handshakeProxy(t, &testAppAuthority{}, nil)
	res := createRequest(t, server, "", bearer(testGrant))
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("create without authority: %d", res.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, res, err := signalingDial(ctx, server, signalPath, bearer(testTicket))
	if err == nil {
		_ = conn.CloseNow()
	}
	if res == nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("signaling without authority: %v %v", res, err)
	}
}

// activityAuthority reports media activity outside the signaling WebSocket.
type activityAuthority struct {
	*testAppAuthority
	mu   sync.Mutex
	last time.Time
}

func (a *activityAuthority) LastActivity(context.Context, appcontrol.Lease) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last, !a.last.IsZero()
}

func (a *activityAuthority) set(t time.Time) {
	a.mu.Lock()
	a.last = t
	a.mu.Unlock()
}

// Live media through the relay keeps quiet signaling open; once media stops too, the idle
// bound ends the session.
func TestAppProxyIdleBoundCountsRelayedMedia(t *testing.T) {
	backend, _ := recordingBackend(t)
	base := &testAppAuthority{endpoint: backend.URL, idle: 300 * time.Millisecond, max: 10 * time.Second}
	a := &activityAuthority{testAppAuthority: base}
	_, server := handshakeProxy(t, base, func(c *AppProxyConfig) { c.Authority = a })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := dialThrough(ctx, server, "", bearer(testKey))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	stop := make(chan struct{})
	go func() {
		for {
			a.set(time.Now())
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	time.Sleep(900 * time.Millisecond)
	base.mu.Lock()
	released := base.releases
	base.mu.Unlock()
	if released != 0 {
		close(stop)
		t.Fatal("quiet signaling ended while media was live")
	}
	close(stop)
	if reason := waitAppRelease(t, base); reason != "idle_timeout" {
		t.Fatalf("after media stopped: %q", reason)
	}
}
