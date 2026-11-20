package loadtest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestWebSocketFixtureRequiresResponses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.json")
	if err := os.WriteFile(path, []byte(`{"exchanges":[
		{"send":{"text":"request"},"expect":{"text":"reply"}},
		{"send":{"base64":"AAE="},"expect":{"base64":"//4="}}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture, err := LoadWebSocketFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	const session = "f03a129db03a129db03a129db03a129d"
	token := "sg_" + strings.Repeat("a", 64)
	var redirectTarget atomic.Bool
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-target" {
			redirectTarget.Store(true)
		}
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.RawQuery != "" {
			t.Error("fixture credential did not stay in the request header")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/redirect-target", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("X-Semaphore-Session-ID", session)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		if kind, data, err := conn.Read(r.Context()); err != nil || kind != websocket.MessageText || string(data) != "request" {
			t.Error("fixture did not send the expected first input")
			return
		}
		if r.URL.Path == "/silent" {
			_, _, _ = conn.Read(r.Context())
			return
		}
		kind := websocket.MessageText
		if r.URL.Path == "/wrong-type" {
			kind = websocket.MessageBinary
		}
		if conn.Write(r.Context(), kind, []byte("reply")) != nil || r.URL.Path == "/wrong-type" {
			return
		}
		if kind, data, err := conn.Read(r.Context()); err != nil || kind != websocket.MessageBinary || string(data) != "\x00\x01" {
			t.Error("fixture did not send the expected second input")
			return
		}
		payload := []byte{255, 254}
		if r.URL.Path == "/wrong-bytes" {
			payload = []byte("private response " + token)
		}
		_ = conn.Write(r.Context(), websocket.MessageBinary, payload)
	}))
	defer api.Close()
	endpoint := "wss" + strings.TrimPrefix(api.URL, "https")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if result, err := fixture.Run(ctx, api.Client(), endpoint+"/echo", token); err != nil || result.SessionID != session || result.Exchanges != 2 {
		t.Fatalf("expected two matched responses: %+v, %v", result, err)
	}
	for _, path := range []string{"/wrong-type", "/wrong-bytes", "/redirect"} {
		if _, err := fixture.Run(ctx, api.Client(), endpoint+path, token); err == nil || strings.Contains(err.Error(), token) {
			t.Fatal("fixture accepted an invalid exchange or exposed the credential")
		}
	}
	if redirectTarget.Load() {
		t.Fatal("fixture followed a redirect")
	}
	short, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stop()
	if _, err := fixture.Run(short, api.Client(), endpoint+"/silent", token); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fixture passed a silent WebSocket: %v", err)
	}
}
