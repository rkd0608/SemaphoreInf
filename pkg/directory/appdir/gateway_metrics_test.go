package appdir

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/metrics"
)

// OPS-04 slice 1 on the real directory: a durable gateway relays one session to a real echo
// worker, and its private metrics listener reports the admission, the session's end and its
// timings with bounded labels only, in agreement with the usage ledger.
func TestPgGatewayMetricsAgreeWithTheLedger(t *testing.T) {
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const tenant = "metrics-tenant-7"
	key, err := s.CreateTenant(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, tenant, spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	reg := metrics.NewRegistry()
	agentMetrics, err := NewAgentMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	// A log read that hangs must not stall the agent: the recycle after the session still
	// happens (OPS-03, ADR-067: shipping runs off the reconcile loop).
	releaseLogs, logsHung := make(chan struct{}), make(chan struct{}, 1)
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- RunAgent(workerCtx, AgentConfig{
			Directory: s, ID: "metrics-worker", Address: "127.0.0.1", TTL: time.Minute, Tick: 20 * time.Millisecond, Metrics: agentMetrics,
			Logs: func(context.Context, appcontrol.ManagedReplica) (string, error) {
				select {
				case logsHung <- struct{}{}:
				default:
				}
				<-releaseLogs
				return "", nil
			},
			Slots: []Slot{{}}, SlotPort: func(int) int { return port },
			Reap: func(context.Context) (int, error) { return 0, nil },
			NewReplica: func(_ context.Context, _ int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
				spec.Command[0], spec.Port, spec.Env = python, port, []string{"PORT=" + strconv.Itoa(port)}
				return agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: port, DevCommand: true})
			},
		})
	}()
	defer func() {
		stopWorker()
		if err := <-workerDone; err != nil {
			t.Errorf("worker shutdown: %v", err)
		}
	}()
	defer close(releaseLogs)
	for ctx.Err() == nil {
		var ready bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_replicas
WHERE agent_id='metrics-worker' AND state='ready' AND held=0)`).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	appMetrics, err := gateway.NewAppMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := metrics.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	metricsCtx, stopMetrics := context.WithCancel(ctx)
	metricsDone := make(chan error, 1)
	go func() { metricsDone <- metrics.Serve(metricsCtx, ln, reg) }()
	defer func() {
		stopMetrics()
		if err := <-metricsDone; err != nil {
			t.Errorf("metrics shutdown: %v", err)
		}
	}()

	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "metrics-gateway", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: g, Authenticator: g, Metrics: appMetrics})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close(ctx) }()
	server := httptest.NewServer(proxy)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/apps/echo/sessions"

	if _, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer wrong-" + key}}}); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key admitted: %v", err)
	}
	select { // the session starts only once a log read is hung
	case <-logsHung:
	case <-ctx.Done():
		t.Fatal("the agent never shipped output")
	}
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		t.Fatal(err)
	}
	sessionID := resp.Header.Get("X-Semaphore-Session-ID")
	defer func() { _ = conn.CloseNow() }()
	for _, text := range []string{"one", "two"} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if _, data, err := conn.Read(ctx); err != nil || string(data) != text {
			t.Fatalf("echo %q: %q %v", text, data, err)
		}
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}

	var body string
	for ctx.Err() == nil {
		r, err := http.Get("http://" + ln.Addr().String() + metrics.Path)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		body = string(data)
		// The echo spec restarts its replica after every session: wait for that recycle too.
		if strings.Contains(body, `semaphore_gateway_sessions_ended_total{reason="closed"} 1`) &&
			strings.Contains(body, `semaphore_agent_recycles_total{outcome="ready"} 1`) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{
		`semaphore_gateway_admissions_total{outcome="admitted",transport="websocket"} 1`,
		`semaphore_gateway_admissions_total{outcome="unauthorized",transport="websocket"} 1`,
		`semaphore_gateway_sessions_ended_total{reason="closed"} 1`,
		`semaphore_gateway_live_sessions 0`,
		`semaphore_gateway_first_response_seconds_count 1`,
		`semaphore_gateway_first_app_message_seconds_count 1`,
		`semaphore_gateway_max_app_gap_seconds_count 1`,
		`semaphore_gateway_session_duration_seconds_count 1`,
		`semaphore_agent_replica_starts_total{outcome="ready"} 1`,
		`semaphore_agent_recycles_total{outcome="ready"} 1`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
	for _, leaked := range []string{sessionID, tenant, key, `app="`, `"echo"`} {
		if leaked != "" && strings.Contains(body, leaked) {
			t.Fatalf("metrics expose identifier %q", leaked)
		}
	}
	rows, err := s.UsageRows(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ledger: %v rows, %v", len(rows), err)
	}
}
