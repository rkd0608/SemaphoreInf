package appcontrol_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func TestAdmittedAppGatewayEchoLifecycle(t *testing.T) {
	for _, docker := range []bool{false, true} {
		name := "cpu_command"
		if docker {
			name = "docker"
		}
		t.Run(name, func(t *testing.T) {
			if docker && os.Getenv("SEMA_TEST_DOCKER") != "1" {
				t.Skip("set SEMA_TEST_DOCKER=1 for actual admitted CPU Docker proof")
			}
			spec, e := appspec.Load("../../apps/examples/echo.json")
			if e != nil {
				t.Fatal(e)
			}
			listener, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := listener.Addr().(*net.TCPAddr).Port
			_ = listener.Close()
			if !docker {
				python, e := exec.LookPath("python3")
				if e != nil {
					t.Fatal(e)
				}
				spec.Command[0] = python
				spec.Port = port
				spec.Env = []string{"PORT=" + strconv.Itoa(port)}
			}
			replica, e := agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: port, DevCommand: !docker})
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				if e := replica.Close(ctx); e != nil {
					t.Error(e)
				}
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if e := replica.Start(ctx); e != nil {
				t.Fatal(e)
			}
			instance := func() string {
				client := http.Client{Timeout: time.Second}
				response, e := client.Get(strings.TrimSuffix(replica.Endpoint(), "/echo") + "/instance")
				if e != nil {
					t.Fatal(e)
				}
				defer func() { _ = response.Body.Close() }()
				data, e := io.ReadAll(response.Body)
				if e != nil {
					t.Fatal(e)
				}
				return string(data)
			}
			first := instance()
			journal, e := appcontrol.OpenUsageLog(filepath.Join(t.TempDir(), "usage.jsonl"))
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = journal.Close() }()
			authority, e := appcontrol.New(appcontrol.Config{Lifetime: ctx, Spec: spec, Replicas: []appcontrol.Replica{replica}, Usage: journal.Record, QueueTimeout: 60 * time.Millisecond})
			if e != nil {
				t.Fatal(e)
			}
			tokenA, tokenB := strings.Repeat("a", 32), strings.Repeat("b", 32)
			proxy, e := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Policies: []gateway.AppPolicy{{TenantID: "tenant-a", Token: tokenA, Apps: []string{"echo"}}, {TenantID: "tenant-b", Token: tokenB, Apps: []string{"echo"}}}, CleanupTimeout: 40 * time.Second})
			if e != nil {
				t.Fatal(e)
			}
			server := httptest.NewServer(proxy)
			defer server.Close()
			defer func() {
				cancel()
				cleanup, done := context.WithTimeout(context.Background(), 45*time.Second)
				defer done()
				if e := proxy.Close(cleanup); e != nil {
					t.Error(e)
				}
			}()
			dial := func(token string) (*websocket.Conn, *http.Response, error) {
				dialCtx, done := context.WithTimeout(ctx, 2*time.Second)
				defer done()
				return websocket.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}})
			}
			connection, _, e := dial(tokenA)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = connection.CloseNow() }()
			for _, kind := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
				payload := []byte("application bytes without a platform envelope")
				if kind == websocket.MessageBinary {
					payload = []byte{0, 1, 255, 128, 0}
				}
				if e := connection.Write(ctx, kind, payload); e != nil {
					t.Fatal(e)
				}
				gotKind, got, e := connection.Read(ctx)
				if e != nil || kind != gotKind || !bytes.Equal(got, payload) {
					t.Fatalf("proxy changed payload: %v", e)
				}
			}
			if other, response, e := dial(tokenB); e == nil {
				_ = other.CloseNow()
				t.Fatal("overcapacity client admitted")
			} else if response == nil || response.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("wrong capacity refusal: %v %+v", e, response)
			}
			if e := authority.RecycleIdle(ctx); e == nil {
				t.Fatal("operator recycle interrupted active client")
			}
			if e := connection.Write(ctx, websocket.MessageText, []byte("still pinned")); e != nil {
				t.Fatal(e)
			}
			if _, got, e := connection.Read(ctx); e != nil || string(got) != "still pinned" {
				t.Fatalf("live session disturbed: %v", e)
			}
			_ = connection.Close(websocket.StatusNormalClosure, "done")
			await := func(sessions int) {
				deadline := time.Now().Add(30 * time.Second)
				for time.Now().Before(deadline) {
					state := authority.Snapshot()
					totals := journal.Totals()
					count := 0
					for _, total := range totals {
						count += total.Sessions
					}
					if state.Held == 0 && state.Draining == 0 && state.Failed == 0 && count == sessions {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("session release incomplete: %+v %+v", authority.Snapshot(), journal.Totals())
			}
			await(1)
			if instance() == first {
				t.Fatal("automatic recycle did not create fresh instance")
			}
			second, _, e := dial(tokenB)
			if e != nil {
				t.Fatal(e)
			}
			if e := second.Write(ctx, websocket.MessageBinary, []byte{2, 3}); e != nil {
				t.Fatal(e)
			}
			if _, _, e := second.Read(ctx); e != nil {
				t.Fatal(e)
			}
			_ = second.Close(websocket.StatusNormalClosure, "done")
			await(2)
			totals := journal.Totals()
			if len(totals) != 2 || totals[0].TenantID != "tenant-a" || totals[1].TenantID != "tenant-b" || totals[0].Sessions != 1 || totals[1].Sessions != 1 || totals[0].SessionMinutes <= 0 {
				t.Fatalf("incorrect tenant usage %+v", totals)
			}
		})
	}
}
