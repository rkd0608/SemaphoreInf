package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const connectSessionID = "0123456789abcdef0123456789abcdef"

func fakeGrants() (func(context.Context) (string, error), *atomic.Int32) {
	var minted atomic.Int32
	return func(context.Context) (string, error) {
		n := minted.Add(1)
		return fmt.Sprintf("sg_%064x", n), nil
	}, &minted
}

// fakeGateway serves the two transports connect speaks, checking the grant on each request.
func fakeGateway(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sg_") {
			http.Error(w, "grant required", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/v1/apps/my-echo/sessions":
			w.Header().Set("X-Semaphore-Session-ID", connectSessionID)
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			kind, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), kind, append([]byte("echo: "), data...))
			_, _, _ = conn.Read(r.Context()) // until the client closes
		case r.URL.Path == "/v1/apps/my-llm/stream/v1/completions":
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			var body bytes.Buffer
			_, _ = body.ReadFrom(r.Body)
			w.Header().Set("X-Semaphore-Session-ID", connectSessionID)
			w.WriteHeader(http.StatusOK)
			for _, chunk := range []string{"data: one\n\n", "data: two\n\n", "data: [DONE]\n\n"} {
				_, _ = w.Write([]byte(chunk))
				w.(http.Flusher).Flush()
				time.Sleep(5 * time.Millisecond)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestConnectWebSocketSendsAndPrintsTheReply(t *testing.T) {
	gateway := fakeGateway(t)
	mint, minted := fakeGrants()
	var out, diag bytes.Buffer
	result, err := runConnectFlow(context.Background(), connectOptions{
		gateway: gateway.URL, app: "my-echo", protocol: "websocket", message: []byte("hi"), timeout: 5 * time.Second,
	}, mint, &out, &diag)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != "echo: hi\n" {
		t.Fatalf("stdout = %q", out.String())
	}
	if result.SessionID != connectSessionID || result.Transport != "websocket" || result.FirstOutput <= 0 || minted.Load() != 1 || result.Attempts != 1 {
		t.Fatalf("result = %+v minted %d", result, minted.Load())
	}
	for _, want := range []string{"session " + connectSessionID, "first output"} {
		if !strings.Contains(diag.String(), want) {
			t.Errorf("diagnostics lack %q:\n%s", want, diag.String())
		}
	}
}

func TestConnectHTTPStreamPrintsBytesAsTheyArrive(t *testing.T) {
	gateway := fakeGateway(t)
	mint, _ := fakeGrants()
	var out, diag bytes.Buffer
	result, err := runConnectFlow(context.Background(), connectOptions{
		gateway: gateway.URL, app: "my-llm", protocol: "http_stream", path: "/v1/completions",
		body: []byte(`{"prompt":"x"}`), contentType: "application/json", timeout: 5 * time.Second,
	}, mint, &out, &diag)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != "data: one\n\ndata: two\n\ndata: [DONE]\n\n" {
		t.Fatalf("stdout = %q", out.String())
	}
	if result.Status != http.StatusOK || result.Chunks < 2 || result.FirstOutput <= 0 || result.FirstOutput >= result.Total {
		t.Fatalf("result = %+v", result)
	}
}

func TestConnectRefusals(t *testing.T) {
	gateway := fakeGateway(t)
	mint, _ := fakeGrants()
	for name, opts := range map[string]connectOptions{
		"webrtc needs a browser":  {gateway: gateway.URL, app: "my-echo", protocol: "webrtc", timeout: time.Second},
		"unknown app path":        {gateway: gateway.URL, app: "missing", protocol: "http_stream", path: "/x", body: []byte("{}"), timeout: time.Second},
		"plain http off loopback": {gateway: "http://gateway.example.test", app: "my-echo", protocol: "websocket", message: []byte("hi"), timeout: time.Second},
	} {
		if _, err := runConnectFlow(context.Background(), opts, mint, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	failing := func(context.Context) (string, error) { return "", errors.New("sessions:mint permission required") }
	_, err := runConnectFlow(context.Background(), connectOptions{gateway: gateway.URL, app: "my-echo", protocol: "websocket", message: []byte("hi"), timeout: time.Second}, failing, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "sessions:mint") {
		t.Fatalf("grant failure err = %v", err)
	}
}

func TestConnectGatewayDefaultsToTheAPIOrigin(t *testing.T) {
	for _, tc := range []struct{ env, base, want string }{
		{"", "https://api.example.test", "https://api.example.test"},
		{"wss://gw.example.test/", "https://api.example.test", "https://gw.example.test"},
		{"https://gw.example.test", "https://api.example.test", "https://gw.example.test"},
	} {
		if got := connectGateway(tc.env, tc.base); got != tc.want {
			t.Errorf("connectGateway(%q, %q) = %q, want %q", tc.env, tc.base, got, tc.want)
		}
	}
}

func TestConnectSummaryStyled(t *testing.T) {
	result := connectResult{App: "my-echo", Transport: "websocket", SessionID: "sess_1", Grant: 40 * time.Millisecond,
		FirstOutput: 85 * time.Millisecond, Total: 210 * time.Millisecond, Bytes: 214, Chunks: 3, Attempts: 2}
	out := &styledBuffer{mode: term.Mode{Unicode: true}}
	printConnectSummary(out, result)
	for _, want := range []string{"✓ Session granted", "session sess_1 · 2 attempts", "40ms", "85ms", "214 B in 3 chunks", "210ms", "› sema-app app logs --follow"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary lacks %q:\n%s", want, out.String())
		}
	}
	var plain bytes.Buffer
	printConnectSummary(&plain, result)
	if plain.String() != "session sess_1 · grant 40 ms · first output 85 ms · total 210 ms · 214 bytes in 3 chunks\n" {
		t.Fatalf("plain summary %q", plain.String())
	}
}

func TestConnectOutsideProjectUsesHTTPFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/apps/my-llm/session-grants") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"data":{"token":"sg_%064x"}}`, 1)
	}))
	defer api.Close()
	t.Setenv("SEMA_API_URL", api.URL)
	t.Setenv("SEMA_API_KEY", "svc_"+strings.Repeat("a", 64))
	t.Setenv("SEMA_GATEWAY_URL", fakeGateway(t).URL)
	var out bytes.Buffer
	err := runConnect([]string{"--org", "org_fixture", "--app", "my-llm", "--path", "/v1/completions", "--body", "{}", "--timeout", "3s"}, &out)
	if err != nil || !strings.Contains(out.String(), "data: [DONE]") {
		t.Fatalf("HTTP output %q, err %v", out.String(), err)
	}
}
