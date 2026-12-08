package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// streamingApp is a CPU http_stream app: POST streams three chunked parts 300 ms apart.
const streamingApp = `
import os, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

class App(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_GET(self):
        body = b"ok"
        self.send_response(200 if self.path == "/health" else 404)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", "0")))
        self.send_response(200 if self.path == "/v1/audio/speech" else 404)
        self.send_header("Content-Type", "application/octet-stream")
        self.send_header("Transfer-Encoding", "chunked")
        self.send_header("X-Saw-Authorization", self.headers.get("Authorization", ""))
        self.end_headers()
        for i, part in enumerate([b"chunk-1;", b"chunk-2;", b"chunk-3;"]):
            if i:
                time.sleep(0.3)
            self.wfile.write(b"%x\r\n%s\r\n" % (len(part), part))
            self.wfile.flush()
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()

ThreadingHTTPServer(("127.0.0.1", int(os.environ["PORT"])), App).serve_forever()
`

// TestGatewayStreamsHTTPAppOnCPU is `sema-app gateway -dev-command` for an http_stream app: the
// static session token admits one streaming request per session, chunks arrive as the app
// flushes them, the platform credential never reaches the app, and each request is metered.
func TestGatewayStreamsHTTPAppOnCPU(t *testing.T) {
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	reservePort := func() int {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		return port
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	appPort, controlPort, sessionPort := reservePort(), reservePort(), reservePort()
	spec.Name, spec.Protocol, spec.Path = "speech", "http_stream", "/v1/audio/speech"
	spec.Command = []string{python, "-u", "-c", streamingApp}
	spec.Port, spec.Env = appPort, []string{"PORT=" + strconv.Itoa(appPort)}
	spec.Scaling.MaxReplicas, spec.Scaling.MinWarm = 1, 1
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	replica, err := agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: appPort, DevCommand: true, BaselineWaitS: 60})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controlToken, sessionToken := strings.Repeat("c", 32), strings.Repeat("s", 32)
	controlAddress, sessionAddress := "127.0.0.1:"+strconv.Itoa(controlPort), "127.0.0.1:"+strconv.Itoa(sessionPort)
	done := make(chan error, 1)
	go func() {
		done <- serveGateway(ctx, replica, spec, controlAddress, sessionAddress, "local", controlToken, sessionToken, filepath.Join(t.TempDir(), "usage.jsonl"))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Error("gateway did not shut down")
		}
	})
	control := func(path string) (int, []byte) {
		r, _ := http.NewRequest(http.MethodGet, "http://"+controlAddress+path, nil)
		r.Header.Set("Authorization", "Bearer "+controlToken)
		response, err := (&http.Client{Timeout: time.Second}).Do(r)
		if err != nil {
			return 0, nil
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, body
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, body := control("/status"); code == http.StatusOK && bytes.Contains(body, []byte(`"ready":true`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("gateway failed to become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}

	streamURL := localSessionURL(spec, sessionAddress)
	if want := "http://" + sessionAddress + "/v1/apps/speech/stream/v1/audio/speech"; streamURL != want {
		t.Fatalf("local stream URL %q, want %q", streamURL, want)
	}
	stream := func(token string) (*http.Response, time.Time) {
		requestCtx, requestCancel := context.WithTimeout(ctx, 20*time.Second)
		t.Cleanup(requestCancel)
		r, err := http.NewRequestWithContext(requestCtx, http.MethodPost, streamURL, strings.NewReader(`{"input":"hello"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		started := time.Now()
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return response, started
	}

	if response, _ := stream(strings.Repeat("x", 32)); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong session token: %d", response.StatusCode)
	} else {
		_ = response.Body.Close()
	}
	// Two requests in a row: the second is admitted only after the first released its slot
	// and restart_after_session brought the replica back.
	for round := range 2 {
		response, started := stream(sessionToken)
		if response.StatusCode != http.StatusOK || response.Header.Get("X-Semaphore-Session-ID") == "" {
			t.Fatalf("round %d: status %d, session %q", round, response.StatusCode, response.Header.Get("X-Semaphore-Session-ID"))
		}
		if saw := response.Header.Get("X-Saw-Authorization"); saw != "" {
			t.Fatalf("the platform credential reached the app: %q", saw)
		}
		reader := bufio.NewReader(response.Body)
		var arrivals []time.Duration
		var body strings.Builder
		for {
			part, err := reader.ReadString(';')
			if part != "" {
				body.WriteString(part)
				arrivals = append(arrivals, time.Since(started))
			}
			if err != nil {
				break
			}
		}
		_ = response.Body.Close()
		if body.String() != "chunk-1;chunk-2;chunk-3;" {
			t.Fatalf("round %d body: %q", round, body.String())
		}
		// The app sleeps 300 ms between chunks; a buffering gateway would deliver them together.
		if len(arrivals) != 3 || arrivals[2]-arrivals[0] < 400*time.Millisecond {
			t.Fatalf("round %d chunks were not incremental: %v", round, arrivals)
		}
	}
	deadline = time.Now().Add(15 * time.Second)
	for {
		code, body := control("/usage")
		if code == http.StatusOK && bytes.Contains(body, []byte(`"sessions":2`)) && bytes.Contains(body, []byte(`"held_sessions":0`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing metering: %d %s", code, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The local gateway refuses only the transport it cannot serve, before binding anything.
func TestGatewayRefusesWebRTCAppsLocally(t *testing.T) {
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Protocol = "webrtc"
	err = serveGateway(context.Background(), &fakeReplica{}, spec, "127.0.0.1:0", "127.0.0.1:0", "local",
		strings.Repeat("c", 32), strings.Repeat("s", 32), filepath.Join(t.TempDir(), "usage.jsonl"))
	if err == nil || !strings.Contains(err.Error(), "webrtc apps need the hosted gateway") {
		t.Fatalf("webrtc app: %v", err)
	}
	if got := localSessionURL(appspec.Spec{Name: "echo", Protocol: "websocket", Path: "/echo"}, "127.0.0.1:8080"); got != "ws://127.0.0.1:8080/v1/apps/echo/sessions" {
		t.Fatalf("websocket URL: %q", got)
	}
}
