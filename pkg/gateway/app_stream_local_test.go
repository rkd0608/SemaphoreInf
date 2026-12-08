package gateway

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// controllerReplica is one always-ready replica behind the local admission controller.
type controllerReplica struct{ endpoint string }

func (r controllerReplica) Ready() bool                   { return true }
func (r controllerReplica) Endpoint() string              { return r.endpoint }
func (r controllerReplica) Recycle(context.Context) error { return nil }
func (r controllerReplica) Restart(context.Context) error { return nil }

// The local gateway composition: the real admission controller with a static session token in
// front of an http_stream app. Chunks reach the client as the app flushes them, and the slot
// is released when the stream ends.
func TestLocalControllerStreamsHTTPAppIncrementally(t *testing.T) {
	const gap = 300 * time.Millisecond
	backend, seen := streamBackend(t, http.StatusOK, http.Header{"Content-Type": {"audio/pcm"}}, []string{"first", "second", "third"}, gap, false)
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Protocol, spec.Path, spec.Recycle = "http_stream", "/v1/audio/speech", "reuse"
	spec.Scaling.MaxReplicas = 1
	controller, err := appcontrol.New(appcontrol.Config{Spec: spec, Replicas: []appcontrol.Replica{controllerReplica{endpoint: backend.URL + spec.Path}},
		Usage: func(context.Context, appcontrol.Usage) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("s", 32)
	proxy, err := NewAppProxy(AppProxyConfig{Authority: controller, Policies: []AppPolicy{{TenantID: "local", Token: token, Apps: []string{"echo"}}}})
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

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/apps/echo/stream/v1/audio/speech", strings.NewReader(`{"input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	started := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Semaphore-Session-ID") == "" {
		t.Fatalf("status %d, session %q", response.StatusCode, response.Header.Get("X-Semaphore-Session-ID"))
	}
	reader := bufio.NewReader(response.Body)
	first := make([]byte, len("first"))
	if _, err := reader.Read(first); err != nil || string(first) != "first" {
		t.Fatalf("first chunk: %q %v", first, err)
	}
	firstAt := time.Since(started)
	rest := make([]byte, 0, 16)
	buf := make([]byte, 16)
	for {
		n, err := reader.Read(buf)
		rest = append(rest, buf[:n]...)
		if err != nil {
			break
		}
	}
	total := time.Since(started)
	if string(rest) != "secondthird" {
		t.Fatalf("rest of the stream: %q", rest)
	}
	// The app sleeps between chunks; a buffering proxy would deliver everything at the end.
	if total-firstAt < gap {
		t.Fatalf("chunks were not incremental: first at %s, end at %s", firstAt, total)
	}
	if method, path, _, header, _ := seen.snapshot(); method != http.MethodPost || path != "/v1/audio/speech" || header.Get("Authorization") != "" {
		t.Fatalf("upstream saw %s %s, authorization %q", method, path, header.Get("Authorization"))
	}
	deadline := time.Now().Add(2 * time.Second)
	for controller.Snapshot().Held != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("stream slot not released: %+v", controller.Snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}

	wrong, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/apps/echo/stream/v1/audio/speech", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	wrong.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 32))
	refused, err := http.DefaultClient.Do(wrong)
	if err != nil {
		t.Fatal(err)
	}
	_ = refused.Body.Close()
	if refused.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", refused.StatusCode)
	}
}
