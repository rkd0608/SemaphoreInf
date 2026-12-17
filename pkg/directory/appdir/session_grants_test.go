package appdir

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

// The server executes COMMIT, then its response is discarded before pgx receives it.
type dropCommitReply struct {
	net.Conn
	armed   *atomic.Bool
	dropped *atomic.Bool
	pending bool
}

func TestPgReuseWorkerRestartsAfterFailedClientHandshake(t *testing.T) {
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key, err := s.CreateTenant(ctx, "reuse-worker")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Recycle = "reuse"
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, "reuse-worker", spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- RunAgent(workerCtx, AgentConfig{
			Directory: s, ID: "reuse-worker", Address: "127.0.0.1", TTL: time.Minute, Tick: 20 * time.Millisecond,
			Slots: []Slot{{}}, SlotPort: func(int) int { return port },
			Reap: func(context.Context) (int, error) { return 0, nil },
			NewReplica: func(_ context.Context, _ int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
				spec.Command[0], spec.Port, spec.Env = python, port, []string{"PORT=" + strconv.Itoa(port)}
				return agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: port, DevCommand: true})
			},
		})
	}()
	instanceURL := "http://127.0.0.1:" + strconv.Itoa(port) + "/instance"
	client := &http.Client{Timeout: time.Second}
	defer func() {
		stopWorker()
		if err := <-workerDone; err != nil {
			t.Errorf("worker shutdown: %v", err)
		}
		if resp, err := client.Get(instanceURL); err == nil {
			_ = resp.Body.Close()
			t.Error("worker still serving after shutdown")
		}
	}()
	readyInstance := func(generation int) string {
		t.Helper()
		for ctx.Err() == nil {
			var ready bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_replicas
WHERE agent_id='reuse-worker' AND state='ready' AND generation=$1 AND held=0)`, generation).Scan(&ready); err != nil {
				t.Fatal(err)
			}
			if ready {
				resp, err := client.Get(instanceURL)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusOK || len(data) == 0 {
					t.Fatalf("worker identity: status=%d err=%v", resp.StatusCode, err)
				}
				return string(data)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("generation %d never became ready", generation)
		return ""
	}
	before := readyInstance(1)
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "reuse-gateway", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: g, Authenticator: g})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close(ctx) }()
	request := httptest.NewRequest(http.MethodGet, "/v1/apps/echo/sessions", nil).WithContext(ctx)
	request.Header = http.Header{
		"Authorization": {"Bearer " + key}, "Connection": {"Upgrade"}, "Upgrade": {"websocket"},
		"Sec-Websocket-Version": {"13"}, "Sec-Websocket-Key": {"MDEyMzQ1Njc4OWFiY2RlZg=="},
	}
	response := httptest.NewRecorder() // Cannot hijack, so the client handshake fails after upstream accept.
	proxy.ServeHTTP(response, request)
	if response.Code != http.StatusNotImplemented {
		t.Fatalf("failed client handshake: got %d", response.Code)
	}
	after := readyInstance(2)
	if before == after {
		t.Fatalf("recycling kept the original worker %q", before)
	}
	if rows, err := s.UsageRows(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("incomplete session was metered: %v, %v", rows, err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+request.URL.Path,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte("echo")); err != nil {
		t.Fatal(err)
	}
	if kind, data, err := conn.Read(ctx); err != nil || kind != websocket.MessageText || string(data) != "echo" {
		t.Fatalf("echo after restart: %v %q %v", kind, data, err)
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	if current := readyInstance(2); current != after {
		t.Fatalf("completed session replaced reusable worker: %q -> %q", after, current)
	}
	if rows, err := s.UsageRows(ctx); err != nil || len(rows) != 1 {
		t.Fatalf("expected exactly one connected session: %v, %v", rows, err)
	}
}

func (c *dropCommitReply) Write(data []byte) (int, error) {
	n, err := c.Conn.Write(data)
	if n == len(data) && err == nil && len(data) == 12 && data[0] == 'Q' &&
		bytes.Equal(data[5:], []byte("commit\x00")) && c.armed.CompareAndSwap(true, false) {
		c.pending = true
	}
	return n, err
}

func (c *dropCommitReply) Read(data []byte) (int, error) {
	n, err := c.Conn.Read(data)
	if c.pending && n > 0 {
		c.pending = false
		c.dropped.Store(true)
		_ = c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestPgSessionGrantRecoversLostCommitAndSweepsAbandonedClaim(t *testing.T) {
	for _, scenario := range []string{"connected", "untouched", "dial_started", "gateway_lost"} {
		t.Run(scenario, func(t *testing.T) { testPgLostGrantCommit(t, scenario) })
	}
}

func testPgLostGrantCommit(t *testing.T, scenario string) {
	s := newOrgRolloutTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Migrate(ctx, "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0023_app_session_duration_policy.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.IssueLocalIdentity(ctx, "grant-commit", "grant-commit@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "grant-commit")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	if scenario != "connected" {
		spec.Recycle = "reuse"
		raw, err = json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, app, "grant-commit", 60)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueSessionGrant(ctx, key.Token, org.ID, app, 10)
	if err != nil {
		t.Fatal(err)
	}
	operatorDuration := 7
	if err := s.UpdateOrgSessionLimits(ctx, org.ID, "", nil, &operatorDuration); err != nil {
		t.Fatal(err)
	}
	agent, err := s.Join(ctx, KindAgent, "grant-commit-agent", "localhost", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		kind, data, err := conn.Read(r.Context())
		if err == nil && conn.Write(r.Context(), kind, data) == nil {
			_, _, _ = conn.Read(r.Context())
		}
	}))
	defer upstream.Close()
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	_, replica, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: "grant-commit-replica", Host: host, Port: port})
	if err != nil || !ok {
		t.Fatalf("claim replica: %t %v", ok, err)
	}
	if err := dir.Transition(ctx, agent, replica.ID, StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}

	cfg := s.pool.Config()
	originalDial := cfg.ConnConfig.DialFunc
	var armed, dropped atomic.Bool
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := originalDial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &dropCommitReply{Conn: conn, armed: &armed, dropped: &dropped}, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	g, err := NewGateway(ctx, GatewayConfig{Store: &Store{pool: pool}, ID: "grant-commit-gateway", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "connected" {
		proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: g, Authenticator: g, GrantAuthority: g})
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(proxy)
		defer server.Close()
		defer func() { _ = proxy.Close(ctx) }()
		endpoint := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/apps/" + app + "/sessions"
		options := &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + grant.Token}}}
		armed.Store(true)
		conn, response, err := websocket.Dial(ctx, endpoint, options)
		if err != nil {
			t.Fatalf("dial after lost commit reply: %v", err)
		}
		defer func() { _ = conn.CloseNow() }()
		session := response.Header.Get("X-Semaphore-Session-ID")
		if !dropped.Load() || session == "" {
			t.Fatalf("fault not exercised: reply dropped=%t session=%q", dropped.Load(), session)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte("echo")); err != nil {
			t.Fatal(err)
		}
		if kind, data, err := conn.Read(ctx); err != nil || kind != websocket.MessageText || string(data) != "echo" {
			t.Fatalf("echo after lost commit: %v %q %v", kind, data, err)
		}
		if retry, res, err := websocket.Dial(ctx, endpoint, options); err == nil || res == nil || res.StatusCode != http.StatusUnauthorized {
			if retry != nil {
				_ = retry.CloseNow()
			}
			t.Fatalf("consumed grant accepted again: %v", err)
		}
		if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		if err := proxy.Close(ctx); err != nil {
			t.Fatal(err)
		}
		var holds, sessions, claims, usage int
		var replicaState string
		if err := s.pool.QueryRow(ctx, `
SELECT r.held, r.state, (SELECT count(*) FROM app_sessions),
       (SELECT count(*) FROM app_session_grants WHERE session_id=$2),
       (SELECT count(*) FROM app_usage WHERE session_id=$2)
FROM app_replicas r WHERE r.replica_id=$1`, replica.ID, session).
			Scan(&holds, &replicaState, &sessions, &claims, &usage); err != nil ||
			holds != 0 || replicaState != StateDraining || sessions != 1 || claims != 1 || usage != 1 || dials.Load() != 1 {
			t.Fatalf("settlement after recovery: holds=%d replica=%s sessions=%d claims=%d usage=%d dials=%d err=%v",
				holds, replicaState, sessions, claims, usage, dials.Load(), err)
		}
		return
	}
	armed.Store(true)
	lease, err := g.AcquireGrant(ctx, grant.Token, app)
	if err != nil || lease.SessionID == "" || lease.MaxDuration != 7*time.Second || !dropped.Load() {
		t.Fatalf("lost commit reply: lease=%+v dropped=%t err=%v", lease, dropped.Load(), err)
	}
	if _, err := g.AcquireGrant(ctx, grant.Token, app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("expected consumed grant, got %v", err)
	}
	var holds, claims int
	if err := s.pool.QueryRow(ctx, `
SELECT r.held, (SELECT count(*) FROM app_session_grants WHERE session_id=$2)
FROM app_replicas r WHERE r.replica_id=$1`, replica.ID, lease.SessionID).Scan(&holds, &claims); err != nil || holds != 1 || claims != 1 {
		t.Fatalf("claim accounting: holds=%d claims=%d err=%v", holds, claims, err)
	}

	member, _ := g.current()
	const dialTimeout = 10 * time.Second
	if scenario != "untouched" {
		if err := g.BeginUpstream(ctx, lease, dialTimeout); err != nil {
			t.Fatal(err)
		}
	}
	wantState, wantReason := StateDraining, "handshake_timeout"
	if scenario == "gateway_lost" {
		wantReason = "gateway_lost"
		if _, err := NewGateway(ctx, g.cfg); err != nil {
			t.Fatal(err)
		}
		if err := g.BeginUpstream(ctx, lease, dialTimeout); !errors.Is(err, ErrFenced) {
			t.Fatalf("fenced gateway allowed to dial: %v", err)
		}
	} else {
		if scenario == "untouched" {
			wantState = StateReady
		}
		if _, err := s.pool.Exec(ctx, "UPDATE app_sessions SET admitted_at=now()-interval '25 seconds' WHERE session_id=$1", lease.SessionID); err != nil {
			t.Fatal(err)
		}
		if err := g.BeginUpstream(ctx, lease, dialTimeout); !errors.Is(err, ErrFenced) {
			t.Fatalf("late dial permitted: %v", err)
		}
		if _, err := s.pool.Exec(ctx, "UPDATE app_sessions SET admitted_at=now()-interval '31 seconds' WHERE session_id=$1", lease.SessionID); err != nil {
			t.Fatal(err)
		}
		if err := g.Connected(ctx, lease); !errors.Is(err, ErrFenced) {
			t.Fatalf("expired handshake connected: %v", err)
		}
		for range 2 {
			if err := s.sweepAbandonedGrants(ctx, member); err != nil {
				t.Fatal(err)
			}
		}
	}
	var state, reason string
	var usage int
	if err := s.pool.QueryRow(ctx, `
SELECT r.held,r.state,s.end_reason,(SELECT count(*) FROM app_usage WHERE session_id=s.session_id)
FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.session_id=$1`, lease.SessionID).Scan(&holds, &state, &reason, &usage); err != nil ||
		holds != 0 || state != wantState || reason != wantReason || usage != 0 {
		t.Fatalf("settlement: holds=%d replica=%s reason=%s usage=%d err=%v", holds, state, reason, usage, err)
	}
}
