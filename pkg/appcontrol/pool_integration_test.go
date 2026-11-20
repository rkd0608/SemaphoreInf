package appcontrol_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func TestDockerWarmPoolScalesAndPreservesPinnedSession(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for real multi-replica CPU container proof")
	}
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	// Hold a pair of ports until both are available, then hand them to Docker.
	var base int
	for range 20 {
		first, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		candidate := first.Addr().(*net.TCPAddr).Port
		second, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: candidate + 1})
		_ = first.Close()
		if err == nil {
			_ = second.Close()
			base = candidate
			break
		}
	}
	if base == 0 {
		t.Fatal("no pair of local test ports available")
	}
	root, cancel := context.WithCancel(context.Background())
	defer cancel()
	journal, err := appcontrol.OpenUsageLog(t.TempDir() + "/usage.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = journal.Close() }()
	pool, err := appcontrol.New(appcontrol.Config{Lifetime: root, Spec: spec, Usage: journal.Record, Factory: func(_ context.Context, index int) (appcontrol.ManagedReplica, error) {
		return agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: base + index})
	}, QueueTimeout: 10 * time.Second, IdleTimeout: 300 * time.Millisecond, ReconcileInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		ctx, done := context.WithTimeout(context.Background(), 45*time.Second)
		defer done()
		if err := pool.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	startCtx, startCancel := context.WithTimeout(root, 35*time.Second)
	defer startCancel()
	if err := pool.Start(startCtx); err != nil {
		t.Fatal(err)
	}
	if state := pool.Snapshot(); state.Ready != 1 || state.Owned != 1 || state.Starting != 0 {
		t.Fatalf("warm floor not ready before serving: %+v", state)
	}
	token := strings.Repeat("w", 32)
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: pool, Policies: []gateway.AppPolicy{{TenantID: "tenant", Token: token, Apps: []string{"echo"}}}, CleanupTimeout: 40 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	defer func() {
		cancel()
		ctx, done := context.WithTimeout(context.Background(), 45*time.Second)
		defer done()
		if err := proxy.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	dial := func() *websocket.Conn {
		ctx, done := context.WithTimeout(root, 12*time.Second)
		defer done()
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := dial()
	defer func() { _ = first.CloseNow() }()
	second := dial()
	defer func() { _ = second.CloseNow() }()
	if state := pool.Snapshot(); state.Owned != 2 || state.Held != 2 || state.Starting != 0 {
		t.Fatalf("queued session did not trigger ready scale-up: %+v", state)
	}
	limited, done := context.WithTimeout(root, 100*time.Millisecond)
	_, err = pool.Acquire(limited, "tenant", "echo")
	done()
	if err == nil {
		t.Fatal("exceeded max_replicas")
	}
	echo := func(c *websocket.Conn, text string) {
		ctx, done := context.WithTimeout(root, 2*time.Second)
		defer done()
		if err := c.Write(ctx, websocket.MessageBinary, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if kind, payload, err := c.Read(ctx); err != nil || kind != websocket.MessageBinary || string(payload) != text {
			t.Fatalf("pinned echo changed: %v", err)
		}
	}
	echo(first, "first remains pinned")
	echo(second, "second is ready")
	_ = second.Close(websocket.StatusNormalClosure, "done")
	deadline := time.Now().Add(35 * time.Second)
	for {
		state := pool.Snapshot()
		if state.Owned == 1 && state.Held == 1 && state.Removing == 0 {
			break
		}
		if state.Failed != 0 || time.Now().After(deadline) {
			t.Fatalf("idle surplus not reaped: %+v", state)
		}
		time.Sleep(20 * time.Millisecond)
	}
	echo(first, "still pinned after another container was recycled and removed")
	_ = first.Close(websocket.StatusNormalClosure, "done")
	deadline = time.Now().Add(35 * time.Second)
	for {
		state := pool.Snapshot()
		if state.Owned == 1 && state.Ready == 1 && state.Held == 0 {
			break
		}
		if state.Failed != 0 || time.Now().After(deadline) {
			t.Fatalf("warm floor not preserved: %+v", state)
		}
		time.Sleep(20 * time.Millisecond)
	}
	totals := journal.Totals()
	if len(totals) != 1 || totals[0].Sessions != 2 {
		t.Fatalf("scaled usage lost: %+v", totals)
	}
}
