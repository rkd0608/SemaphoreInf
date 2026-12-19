package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// CORE-03f local acceptance: one admitted streaming HTTP request, proxied opaquely with the
// platform's credentials stripped, incremental chunks, the platform's bounds and exactly one
// release per session.

// streamBackend serves one streaming app: it records what it received, answers with the given
// status and header, then writes the given chunks with the given spacing, flushing each.
func streamBackend(t *testing.T, status int, header http.Header, chunks []string, gap time.Duration, stallAfterHeaders bool) (*httptest.Server, *streamSeen) {
	t.Helper()
	seen := &streamSeen{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen.record(r, body)
		for name, values := range header {
			w.Header()[name] = values
		}
		w.WriteHeader(status)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush() // headers must reach the gateway before the stall
		}
		if stallAfterHeaders {
			<-r.Context().Done()
			return
		}
		for _, chunk := range chunks {
			_, _ = io.WriteString(w, chunk)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			if gap > 0 {
				time.Sleep(gap)
			}
		}
	}))
	t.Cleanup(backend.Close)
	return backend, seen
}

// streamSeen records the one upstream request the app received.
type streamSeen struct {
	mu      sync.Mutex
	method  string
	path    string
	query   string
	header  http.Header
	body    string
	touched bool
}

// connectedCount reads the authority's usage starts under its lock.
func connectedCount(a *testAppAuthority) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.connected
}

func (s *streamSeen) record(r *http.Request, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.method, s.path, s.query = r.Method, r.URL.Path, r.URL.RawQuery
	s.header = r.Header.Clone()
	s.body = string(body)
	s.touched = true
}

func (s *streamSeen) snapshot() (string, string, string, http.Header, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.method, s.path, s.query, s.header, s.body
}

// streamRequest sends one streaming request and returns the response and the read body.
func streamRequest(t *testing.T, server *httptest.Server, method, path, token, body string) (*http.Response, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Customer-Own", "opaque")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	return response, string(data)
}

func TestAppStreamProxiesMethodPathHeadersAndBytesOpaque(t *testing.T) {
	backend, seen := streamBackend(t, http.StatusCreated, http.Header{"X-App-Own": {"answer"}}, []string{"chunk-", "one"}, 0, false)
	backendURL := backend.URL
	a := &testAppAuthority{endpoint: backendURL, idle: 5 * time.Second, max: 30 * time.Second}
	_, server := testAppProxy(t, a)
	response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream/v1/chat/completions?model=x&opaque=2", strings.Repeat("s", 32), `{"prompt":"hello"}`)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("status: %d", response.StatusCode)
	}
	if body != "chunk-one" {
		t.Fatalf("body: %q", body)
	}
	if got := response.Header.Get("X-App-Own"); got != "answer" {
		t.Fatalf("the app's own header was not forwarded: %q", got)
	}
	if got := response.Header.Get("X-Semaphore-Session-ID"); got != "test-session" {
		t.Fatalf("session header: %q", got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache header: %q", got)
	}
	method, path, query, header, requestBody := seen.snapshot()
	if method != http.MethodPost || path != "/v1/chat/completions" || query != "model=x&opaque=2" {
		t.Fatalf("upstream request: %s %s?%s", method, path, query)
	}
	if requestBody != `{"prompt":"hello"}` {
		t.Fatalf("request body: %q", requestBody)
	}
	if header.Get("Content-Length") != strconv.Itoa(len(requestBody)) {
		t.Fatalf("upstream lost request length: %v", header)
	}
	if header.Get("X-Customer-Own") != "opaque" {
		t.Fatalf("a customer header was dropped: %v", header)
	}
	if header.Get("Content-Type") != "application/json" {
		t.Fatalf("content type was dropped: %v", header)
	}
	if header.Get("Authorization") != "" || header.Get("Cookie") != "" {
		t.Fatal("a platform or browser credential reached the app")
	}
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatalf("release reason: %s", reason)
	}
}

func TestAppStreamDeliversChunksIncrementally(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, []string{"a", "b", "c"}, 120*time.Millisecond, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 30 * time.Second}
	_, server := testAppProxy(t, a)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/apps/echo/stream", strings.NewReader("x"))
	request.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var arrivals []time.Duration
	start := time.Now()
	buffer := make([]byte, 1)
	for len(arrivals) < 3 {
		if _, err := io.ReadFull(response.Body, buffer); err != nil {
			t.Fatalf("read: %v", err)
		}
		arrivals = append(arrivals, time.Since(start))
	}
	if arrivals[2]-arrivals[0] < 100*time.Millisecond {
		t.Fatalf("the response was buffered instead of streamed: %v", arrivals)
	}
}

func TestAppStreamEmptyAnswerStillSettlesWithZeroStreamTime(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, nil, 0, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 5 * time.Second}
	_, server := testAppProxy(t, a)
	response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("empty answer: %d %q", response.StatusCode, body)
	}
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatalf("release reason: %s", reason)
	}
	if connectedCount(a) != 1 {
		t.Fatalf("an empty completed answer must still connect once: %d", a.connected)
	}
}

func TestAppStreamUpstreamErrorAnswerIsTheAppsOwn(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusInternalServerError, http.Header{"X-App-Own": {"still-mine"}}, []string{"error detail"}, 0, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 5 * time.Second}
	_, server := testAppProxy(t, a)
	response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusInternalServerError || body != "error detail" {
		t.Fatalf("the app's error answer was replaced: %d %q", response.StatusCode, body)
	}
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatalf("an answered error is a normal end: %s", reason)
	}
}

func TestAppStreamRefusesWithoutCredentialAndBeforeAdmission(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, nil, 0, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 5 * time.Second}
	_, server := testAppProxy(t, a)
	// No credential: 401, nothing admitted or released.
	response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream", "", "")
	if response.StatusCode != http.StatusUnauthorized || body == "" {
		t.Fatalf("unauthenticated stream: %d", response.StatusCode)
	}
	// A WebRTC attach ticket is the wrong credential for this route.
	response, _ = streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream", "wa_ticket", "")
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("attach ticket on the stream route: %d", response.StatusCode)
	}
	// A declared request beyond the bound never reserves a slot. The bound here is small, so
	// the refusal is exercised with real bytes and a truthful length.
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority:       &testAppAuthority{endpoint: backend.URL},
		Authenticator:   streamAuthenticator{},
		MaxMessageBytes: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	bound := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = proxy.Close(ctx)
		bound.Close()
	})
	request, _ := http.NewRequest(http.MethodPost, bound.URL+"/v1/apps/echo/stream", strings.NewReader(strings.Repeat("x", 128)))
	request.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	result, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, result.Body)
	_ = result.Body.Close()
	if result.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized declared request: %d", result.StatusCode)
	}
	if a.acquires != 0 || a.releases != 0 {
		t.Fatalf("refused requests must not admit or release: %d %d", a.acquires, a.releases)
	}
	// The route only exists behind the platform prefix.
	response, _ = streamRequest(t, server, http.MethodPost, "/v1/apps/echo/streams", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route: %d", response.StatusCode)
	}
	// Unsupported verbs are refused with the allowed set.
	response, _ = streamRequest(t, server, http.MethodHead, "/v1/apps/echo/stream", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("HEAD on the stream route: %d", response.StatusCode)
	}
	if allow := response.Header.Get("Allow"); !strings.Contains(allow, "POST") || !strings.Contains(allow, "OPTIONS") {
		t.Fatalf("Allow header: %q", allow)
	}
}

func TestAppStreamClientLeavingAfterTheFirstByteEndsOnce(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, []string{"a", "b", "c"}, 200*time.Millisecond, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: 10 * time.Second, max: 30 * time.Second}
	_, server := testAppProxy(t, a)
	ctx, cancel := context.WithCancel(context.Background())
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/apps/echo/stream", strings.NewReader("x"))
	request.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 1)
	if _, err := io.ReadFull(response.Body, buffer); err != nil {
		t.Fatal(err)
	}
	// The client walks away mid-stream.
	_ = response.Body.Close()
	cancel()
	if reason := waitAppRelease(t, a); reason != "client_disconnected" {
		t.Fatalf("release reason: %s", reason)
	}
	if connectedCount(a) != 1 {
		t.Fatalf("usage must start at the first byte: %d", a.connected)
	}
	a.mu.Lock()
	releases := a.releases
	a.mu.Unlock()
	if releases != 1 {
		t.Fatalf("the session must settle exactly once: %d", releases)
	}
}

func TestAppStreamIdleAndDurationBoundsEndTheSession(t *testing.T) {
	// Headers arrive, then the app never sends a byte: the idle bound ends the request.
	backend, _ := streamBackend(t, http.StatusOK, nil, nil, 0, true)
	a := &testAppAuthority{endpoint: backend.URL, idle: 100 * time.Millisecond, max: 30 * time.Second}
	_, server := testAppProxy(t, a)
	response, _ := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream", strings.Repeat("s", 32), "")
	_ = response.Body.Close()
	if reason := waitAppRelease(t, a); reason != "idle_timeout" {
		t.Fatalf("release reason: %s", reason)
	}
	if connectedCount(a) != 0 {
		t.Fatalf("no first byte means no usage start: %d", a.connected)
	}
	// A stream that keeps producing past its maximum duration is ended by it.
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		for {
			if _, err := io.WriteString(w, "x"); err != nil {
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(fast.Close)
	b := &testAppAuthority{endpoint: fast.URL, idle: 30 * time.Second, max: 150 * time.Millisecond}
	_, serverB := testAppProxy(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, serverB.URL+"/v1/apps/echo/stream", strings.NewReader("x"))
	request.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	result, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, result.Body)
	_ = result.Body.Close()
	if reason := waitAppRelease(t, b); reason != "max_duration" {
		t.Fatalf("release reason: %s", reason)
	}
}

// testGrantAuthority redeems one scoped credential and reserves the slot.
type testGrantAuthority struct {
	mu       sync.Mutex
	grants   int
	endpoint string
}

func (g *testGrantAuthority) AcquireGrant(_ context.Context, grant, app string) (appcontrol.Lease, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !strings.HasPrefix(grant, "sg_") || app != "echo" {
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	g.grants++
	return appcontrol.Lease{SessionID: "grant-session", TenantID: "tenant", App: "echo", Endpoint: g.endpoint, IdleTimeout: time.Second, MaxDuration: 5 * time.Second}, nil
}

func TestAppStreamAdmitsWithASessionGrant(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, []string{"tokens"}, 0, false)
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority:      &testAppAuthority{endpoint: backend.URL},
		Authenticator:  streamAuthenticator{},
		GrantAuthority: &testGrantAuthority{endpoint: backend.URL},
	})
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
	response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream", "sg_scoped", `{"q":1}`)
	if response.StatusCode != http.StatusOK || body != "tokens" {
		t.Fatalf("grant-admitted stream: %d %q", response.StatusCode, body)
	}
	if got := response.Header.Get("X-Semaphore-Session-ID"); got != "grant-session" {
		t.Fatalf("session header: %q", got)
	}
}

// streamAuthenticator resolves one API key for the direct-authority configuration.
type streamAuthenticator struct{}

func (streamAuthenticator) Authenticate(_ context.Context, key string) (string, error) {
	if key == strings.Repeat("s", 32) {
		return "tenant", nil
	}
	return "", appcontrol.ErrUnknownApp
}

func TestAppStreamAnswersAPreflight(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, nil, 0, false)
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority:      &testAppAuthority{endpoint: backend.URL},
		Authenticator:  streamAuthenticator{},
		AllowedOrigins: []string{"https://app.example.test"},
	})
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
	request, _ := http.NewRequest(http.MethodOptions, server.URL+"/v1/apps/echo/stream", nil)
	request.Header.Set("Origin", "https://app.example.test")
	request.Header.Set("Access-Control-Request-Method", http.MethodPost)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight: %d", response.StatusCode)
	}
	if methods := response.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(methods, "POST") {
		t.Fatalf("preflight methods: %q", methods)
	}
}

// The end-to-end route shape: the platform prefix carries the app; everything after /stream is
// the app's own path, including an empty one.
func TestAppStreamRouteParsing(t *testing.T) {
	for _, tc := range []struct {
		path string
		app  string
		ok   bool
	}{
		{"/v1/apps/echo/stream", "echo", true},
		{"/v1/apps/echo/stream/", "echo", true},
		{"/v1/apps/echo/stream/v1/chat/completions", "echo", true},
		{"/v1/apps/echo/stream/deep/path/x?q=1", "echo", true},
		{"/v1/apps/echo/streams", "", false},
		{"/v1/apps/echo/session", "", false},
		{"/v1/stream", "", false},
	} {
		route, ok := parseAppRoute(tc.path)
		if ok != tc.ok || (ok && route.kind != routeStream) || (ok && route.app != tc.app) {
			t.Fatalf("route %q: %+v ok=%v", tc.path, route, ok)
		}
	}
}

// The streaming proxy must never buffer the whole response: the first chunk leaves while the
// app is still producing the second.
func TestAppStreamFirstChunkLeavesBeforeTheResponseEnds(t *testing.T) {
	second := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "first")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-second // the app is still producing the rest
		_, _ = io.WriteString(w, "second")
	}))
	t.Cleanup(backend.Close)
	a := &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 30 * time.Second}
	_, server := testAppProxy(t, a)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/apps/echo/stream", strings.NewReader("x"))
	request.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	buffer := make([]byte, 5)
	if _, err := io.ReadFull(response.Body, buffer); err != nil {
		t.Fatalf("the first chunk did not arrive while the app was still producing: %v", err)
	}
	if string(buffer) != "first" {
		t.Fatalf("first chunk: %q", buffer)
	}
	close(second)
	rest, _ := io.ReadAll(response.Body)
	if string(rest) != "second" {
		t.Fatalf("rest: %q", rest)
	}
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatalf("release reason: %s", reason)
	}
}

func TestAppStreamUnknownLengthStaysChunked(t *testing.T) {
	backend, seen := streamBackend(t, http.StatusOK, nil, []string{"ok"}, 0, false)
	_, server := testAppProxy(t, &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 30 * time.Second})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/apps/echo/stream/upload", io.NopCloser(strings.NewReader("payload")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _, _, headers, body := seen.snapshot()
	if resp.StatusCode != 200 || body != "payload" || headers.Get("Content-Length") != "" {
		t.Fatalf("status %d body %q headers %v", resp.StatusCode, body, headers)
	}
}
