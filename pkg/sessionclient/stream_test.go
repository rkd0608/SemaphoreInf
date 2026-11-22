package sessionclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The streaming client mirrors the WebSocket client's contract: one-use grants, an admission
// deadline, a refusal read as a refusal, and the app's own answer streamed opaquely.

func TestStreamHTTPReturnsTheAppsAnswerAndSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/apps/echo/stream/v1/chat" {
			t.Errorf("path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("no admission credential")
		}
		w.Header().Set("X-Semaphore-Session-ID", strings.Repeat("a", 32))
		w.Header().Set("X-App-Own", "answer")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "tok")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		_, _ = io.WriteString(w, "ens")
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	response, id, err := StreamHTTP(ctx, server.URL+"/v1/apps/echo", "sg_"+strings.Repeat("ab", 32), http.MethodPost, "/v1/chat", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if id != strings.Repeat("a", 32) || response.StatusCode != http.StatusOK {
		t.Fatalf("session %q status %d", id, response.StatusCode)
	}
	if got := response.Header.Get("X-App-Own"); got != "answer" {
		t.Fatalf("app header: %q", got)
	}
	result, err := ReadStream(response, started)
	if err != nil {
		t.Fatal(err)
	}
	if result.Bytes != 6 || result.Chunks < 1 || result.FirstByte <= 0 {
		t.Fatalf("result: %+v", result)
	}
}

func TestStreamHTTPReadsRefusalsBeforeTheAppAnswers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "app capacity unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := StreamHTTP(ctx, server.URL, "sg_"+strings.Repeat("ab", 32), http.MethodPost, "", "", nil)
	var refused UpgradeError
	if !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable || refused.RetryAfter != 2*time.Second {
		t.Fatalf("refusal: %+v (%T)", err, err)
	}
	// A malformed grant never leaves the client.
	if _, _, err := StreamHTTP(ctx, server.URL, "sg_short", http.MethodPost, "", "", nil); err == nil {
		t.Fatal("malformed grant accepted")
	}
	// Plain http is refused unless numeric loopback.
	if _, _, err := StreamHTTP(ctx, "http://example.test:1", "sg_"+strings.Repeat("ab", 32), http.MethodPost, "", "", nil); err == nil {
		t.Fatal("non-loopback http accepted")
	}
}
