package gateway

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func regressionStreamProxy(t *testing.T, a *testAppAuthority, timeout time.Duration) *httptest.Server {
	t.Helper()
	proxy, err := NewAppProxy(AppProxyConfig{Authority: a, Authenticator: streamAuthenticator{}, HandshakeTimeout: timeout, AllowedOrigins: []string{"https://app.example.test"}})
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
	return server
}

func TestAppStreamBodyOutlivesSetupDeadline(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, []string{"first", "second", "third"}, 600*time.Millisecond, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 3 * time.Second}
	server := regressionStreamProxy(t, a, time.Second)
	response, body := streamRequest(t, server, http.MethodGet, "/v1/apps/echo/stream", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusOK || body != "firstsecondthird" {
		t.Fatalf("stream truncated: %d %q", response.StatusCode, body)
	}
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatal(reason)
	}
}

func TestAppStreamSetupStillBoundsResponseHeaders(t *testing.T) {
	exited := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(exited); <-r.Context().Done() }))
	defer backend.Close()
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 3 * time.Second}
	server := regressionStreamProxy(t, a, time.Second)
	response, _ := streamRequest(t, server, http.MethodGet, "/v1/apps/echo/stream", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", response.StatusCode)
	}
	if reason := waitAppRelease(t, a); reason != "handshake_failed" {
		t.Fatal(reason)
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("upstream not canceled")
	}
}

func TestAppStreamPreservesEscapedSuffixAndRejectsEncodedPrefix(t *testing.T) {
	paths := make(chan string, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { paths <- r.RequestURI; _, _ = io.WriteString(w, "ok") }))
	defer backend.Close()
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 3 * time.Second}
	server := regressionStreamProxy(t, a, time.Second)
	response, body := streamRequest(t, server, http.MethodGet, "/v1/apps/echo/stream/a%2Fb/%252F?q=%2F", strings.Repeat("s", 32), "")
	if response.StatusCode != 200 || body != "ok" {
		t.Fatalf("%d %q", response.StatusCode, body)
	}
	if got := <-paths; got != "/a%2Fb/%252F?q=%2F" {
		t.Fatalf("upstream URI %q", got)
	}
	waitAppRelease(t, a)
	response, _ = streamRequest(t, server, http.MethodGet, "/v1/apps/echo/%73tream/x", strings.Repeat("s", 32), "")
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("encoded platform prefix: %d", response.StatusCode)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.acquires != 1 {
		t.Fatalf("invalid path admitted: %d", a.acquires)
	}
}

func TestAppStreamCORSOnAnswerAndRefusal(t *testing.T) {
	backend, _ := streamBackend(t, 200, http.Header{"Access-Control-Allow-Origin": {"https://wrong.test"}, "Vary": {"Accept"}}, []string{"ok"}, 0, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: time.Second, max: 3 * time.Second}
	server := regressionStreamProxy(t, a, time.Second)
	for _, tc := range []struct {
		origin, token string
		status        int
		allowed       string
	}{
		{"https://app.example.test", strings.Repeat("s", 32), 200, "https://app.example.test"},
		{"https://app.example.test", "", 401, "https://app.example.test"},
		{"https://blocked.test", strings.Repeat("s", 32), 403, ""},
	} {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/apps/echo/stream", nil)
		request.Header.Set("Origin", tc.origin)
		if tc.token != "" {
			request.Header.Set("Authorization", "Bearer "+tc.token)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != tc.status || response.Header.Get("Access-Control-Allow-Origin") != tc.allowed {
			t.Fatalf("CORS response: %d %v", response.StatusCode, response.Header)
		}
		if tc.allowed != "" && (!headerHasToken(response.Header.Values("Vary"), "Origin") || !strings.Contains(response.Header.Get("Access-Control-Expose-Headers"), "X-Semaphore-Session-ID")) {
			t.Fatalf("missing browser headers: %v", response.Header)
		}
	}
}

// Fill the bounded reader channel, then cancel while the producer is blocked on send.
func TestAppStreamReaderStopsWhenConsumerLeaves(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, finished := readAppStream(ctx, strings.NewReader(strings.Repeat("x", 256*1024)))
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("reader leaked after cancellation")
	}
}

func TestAppStreamSlowClientCannotHoldLeasePastMaximum(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := strings.Repeat("x", 32*1024)
		for {
			if _, err := io.WriteString(w, data); err != nil {
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
		}
	}))
	defer backend.Close()
	a := &testAppAuthority{endpoint: backend.URL, idle: 3 * time.Second, max: 200 * time.Millisecond}
	server := regressionStreamProxy(t, a, time.Second)
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(1024)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprintf(conn, "GET /v1/apps/echo/stream HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer %s\r\n\r\n", strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	// Do not consume the body: the gateway must interrupt its blocked socket write.
	if reason := waitAppRelease(t, a); reason != "max_duration" {
		t.Fatalf("slow client ending: %s", reason)
	}
}

func TestAppStreamSetupBoundsStalledClientUpload(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer backend.Close()
	a := &testAppAuthority{endpoint: backend.URL, idle: 3 * time.Second, max: 5 * time.Second}
	server := regressionStreamProxy(t, a, time.Second)
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprintf(conn, "POST /v1/apps/echo/stream HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\nx", strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	// Keep the connection open without sending the remaining declared request body.
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", response.StatusCode)
	}
	if reason := waitAppRelease(t, a); reason != "handshake_failed" {
		t.Fatal(reason)
	}
}
