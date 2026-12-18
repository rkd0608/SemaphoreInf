package directory_test

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"

	"github.com/semaphoreinf/platform/internal/testpki"
	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/agentrpc"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/placement"
	"github.com/semaphoreinf/platform/pkg/protocol/agentpb"
	"github.com/semaphoreinf/platform/pkg/sessions"
)

func TestPgAuthenticatedAgentLifecycleRPC(t *testing.T) {
	dsn, python := os.Getenv("SEMA_TEST_PG"), os.Getenv("SEMA_TEST_PYTHON")
	if dsn == "" || python == "" {
		t.Skip("Postgres and Python required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := directory.NewPgLedger(ctx, dsn, directory.DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.ApplyDevelopmentSchema(ctx, "../../infra/migrations"); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	defer func() {
		_, _ = pool.Exec(context.Background(), `TRUNCATE sessions,session_epochs,session_events,metering_ticks,activation_fleet CASCADE`)
	}()
	if err = db.SeedFleet(ctx, placement.FleetSnapshot{Hosts: []placement.Host{{ID: "h", Pool: "p", Zone: "z", GPUClass: "fake", MemoryBytes: 1000, Healthy: true}}}); err != nil {
		t.Fatal(err)
	}
	ca := testpki.New(t)
	cpURI, workerURI := "spiffe://semaphore.local/control-plane/cp", "spiffe://semaphore.local/agent/a"
	cp, worker := ca.Leaf(t, cpURI), ca.Leaf(t, workerURI)
	authorityServer, err := agentrpc.Server(cp.Config, workerURI)
	if err != nil {
		t.Fatal(err)
	}
	defer authorityServer.Stop()
	agentpb.RegisterLeaseAuthorityServiceServer(authorityServer, &agentrpc.LeaseServer{Authority: db, AgentID: "a"})
	authorityListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = authorityListener.Close() }()
	go func() { _ = authorityServer.Serve(authorityListener) }()
	back, err := agentrpc.Client(authorityListener.Addr().String(), worker.Config, cpURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = back.Close() }()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	snapshots := t.TempDir()
	runtime := &agent.PythonRuntime{Lifetime: ctx, Absent: func(context.Context, agent.ProcessSpec, directory.Epoch) error { return nil }, Command: func(s agent.ProcessSpec) (string, []string, []string) {
		return python, []string{"-m", "semaphore_runner.testing", "--fake", "--session", s.SessionID, "--runner", s.RunnerID, "--profile", root + "/adapters/profiles/fake_duplex.yaml", "--snapshots", snapshots}, append(os.Environ(), "PYTHONPATH="+root+"/protocol/python:"+root+"/adapters/src:"+root+"/runner/src")
	}}
	defer runtime.Close()
	connectAgent := func() (*grpc.Server, *agentrpc.RuntimeClient) {
		t.Helper()
		server, err := agentrpc.Server(worker.Config, cpURI)
		if err != nil {
			t.Fatal(err)
		}
		agentpb.RegisterAgentControlServiceServer(server, &agentrpc.AgentServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(back), AgentID: "a"})
		agentpb.RegisterAgentMediaServiceServer(server, &agentrpc.MediaServer{Runtime: runtime, Authority: agentpb.NewLeaseAuthorityServiceClient(back), AgentID: "a"})
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = server.Serve(listener) }()
		conn, err := agentrpc.Client(listener.Addr().String(), cp.Config, workerURI)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { server.Stop(); _ = conn.Close(); _ = listener.Close() })
		return server, &agentrpc.RuntimeClient{Client: agentpb.NewAgentControlServiceClient(conn), Media: agentpb.NewAgentMediaServiceClient(conn)}
	}
	agentServer, remote := connectAgent()
	controller := &agent.ActivationController{Authority: db, Runtime: remote, AgentID: "a", Clk: agent.ClockFunc(time.Now)}
	token := strings.Repeat("t", 32)
	model := sessions.Model{Revision: "fake@1", SLO: "test", Memory: "bounded", Pool: "p", Zone: "z", Transport: "ws", PriceVersion: 1, Profile: admission.Profile{Key: "fake-rpc", GPUClass: "fake", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 10, PauseCapable: true}}
	hub := gateway.NewHub(gateway.Config{
		SourceFailure: func(err error) bool { return errors.Is(err, agentrpc.ErrStreamGap) },
		AuthorizeResume: func(_ context.Context, _ string, supplied string) error {
			if subtle.ConstantTimeCompare([]byte(token), []byte(supplied)) != 1 {
				return errors.New("unauthorized")
			}
			return nil
		},
		ManagedResume: func(ctx context.Context, id string, cur directory.Epoch) (directory.Epoch, error) {
			return controller.Resume(ctx, "t", id, cur.Epoch)
		},
		ResumeOnly: func(ctx context.Context, id string) (bool, error) {
			s, err := db.ManagedSession(ctx, "t", id)
			return s.Status == "RECOVERING", err
		},
	}, db, func(id string) (gateway.RunnerLink, gateway.RunnerSource) {
		state, err := db.ManagedSession(ctx, "t", id)
		if err != nil {
			return nil, nil
		}
		e, err := db.Current(ctx, id)
		if err != nil {
			return nil, nil
		}
		mesh, err := remote.OpenMesh(ctx, ctx, agent.ProcessSpec{SessionID: id, RunnerID: e.OwnerRunner, ModelRevision: state.Intent.Request.ModelRevision, LeaseEpoch: e.Epoch})
		if err != nil {
			return nil, nil
		}
		return mesh, mesh
	}, nil, nil)
	defer hub.Close()
	defer remote.Close()
	handler, err := sessions.NewHandler(sessions.Config{Authority: db, Launcher: controller, AgentID: "a", HostID: "h", Realtime: gateway.NewTerminus(hub, nil), Policies: []sessions.Policy{{TenantID: "t", Token: token, Models: map[string]sessions.Model{"fake": model}}}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	w := call("POST", "/v1/sessions", `{"id":"rpc","model":"fake"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ACTIVE") {
		t.Fatal(w.Code, w.Body)
	}
	entries, err := db.ManagedSessions(ctx, "a")
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	id := entries[0].Intent.Request.Placement.SessionID
	mesh := runtime.Mesh(id)
	if mesh == nil {
		t.Fatal("agent never started Python")
	}
	if _, err = db.AgentSession(ctx, "foreign-agent", id); err == nil {
		t.Fatal("cross-agent lookup accepted")
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err = db.AgentSession(cancelled, "a", id); err == nil {
		t.Fatal("cancelled lookup succeeded")
	}
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(httpServer.URL, "http")+"/v1/legacy-realtime/rpc", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	generate := func(epoch float64) {
		t.Helper()
		for _, frame := range []string{`{"type":"input_audio_buffer.append","audio":"AA=="}`, `{"type":"input_audio_buffer.commit"}`} {
			if err := ws.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
		for {
			_, raw, err := ws.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var event map[string]any
			if err = json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event["type"] == "response.output_audio.delta" {
				if event["lease_epoch"] != epoch {
					t.Fatal("wrong RPC media epoch", event)
				}
				return
			}
		}
	}
	generate(1)
	resume, _ := json.Marshal(map[string]any{"type": "session.resume", "resume_token": token, "last_acked_seq": 0})
	if err = ws.Write(ctx, websocket.MessageText, resume); err != nil {
		t.Fatal(err)
	}
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var event map[string]any
		_ = json.Unmarshal(raw, &event)
		if event["type"] == "session.resumed" {
			if event["lease_epoch"] != float64(2) {
				t.Fatal(event)
			}
			break
		}
	}
	generate(2)
	if runtime.Mesh(id) != mesh {
		t.Fatal("RPC retry/rebind replaced process")
	}
	// Losing the agent is not evidence that execution stopped: keep its capacity claim.
	agentServer.Stop()
	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatal("media disconnect was silent", err)
		}
		var event map[string]any
		_ = json.Unmarshal(raw, &event)
		if event["type"] == "session.state_lost" {
			break
		}
	}
	if _, err = controller.Resume(ctx, "t", id, 2); err == nil {
		t.Fatal("gapped media claimed successful resume")
	}
	current, err := db.Current(ctx, id)
	if err != nil || current.Epoch != 2 {
		t.Fatal("gap advanced epoch", current, err)
	}

	w = call("DELETE", "/v1/sessions/rpc", "")
	if w.Code != 202 || !strings.Contains(w.Body.String(), "DRAINING") {
		t.Fatal(w.Code, w.Body)
	}
	fleet, err := db.Fleet(ctx)
	if err != nil || len(fleet.Reservations) != 1 {
		t.Fatal("disconnect freed capacity", fleet, err)
	}
	_, recovered := connectAgent()
	controller.Runtime = recovered
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	fleet, err = db.Fleet(ctx)
	if err != nil || len(fleet.Reservations) != 0 {
		t.Fatal(fleet, err)
	}
	select {
	case <-mesh.Done():
	case <-ctx.Done():
		t.Fatal("agent child not reaped")
	}
}
