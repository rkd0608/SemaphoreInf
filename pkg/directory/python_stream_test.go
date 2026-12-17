package directory_test

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/placement"
	"github.com/semaphoreinf/platform/pkg/sessions"
)

// A real runtime with one dropped rebind acknowledgement exercises durable RECOVERING.
type droppedRebind struct {
	*agent.PythonRuntime
	drop bool
}

func (r *droppedRebind) Rebind(ctx context.Context, s agent.ProcessSpec, e directory.Epoch) error {
	if r.drop {
		r.drop = false
		return errors.New("injected rebind failure")
	}
	return r.PythonRuntime.Rebind(ctx, s, e)
}

func TestPgManagedPythonStreaming(t *testing.T) {
	dsn, python := os.Getenv("SEMA_TEST_PG"), os.Getenv("SEMA_TEST_PYTHON")
	if dsn == "" || python == "" {
		t.Skip("Postgres and Python required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, err := directory.NewPgLedger(ctx, dsn, 2*time.Second)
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
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	snapshots := t.TempDir()
	runtime := &agent.PythonRuntime{Lifetime: ctx, Absent: func(context.Context, agent.ProcessSpec, directory.Epoch) error { return nil }, Command: func(s agent.ProcessSpec) (string, []string, []string) {
		return python, []string{"-m", "semaphore_runner.testing", "--fake", "--session", s.SessionID, "--runner", s.RunnerID, "--profile", root + "/adapters/profiles/fake_duplex.yaml", "--snapshots", snapshots}, append(os.Environ(), "PYTHONPATH="+root+"/protocol/python:"+root+"/adapters/src:"+root+"/runner/src")
	}}
	defer runtime.Close()
	controller := &agent.ActivationController{Authority: db, Runtime: &droppedRebind{PythonRuntime: runtime, drop: true}, AgentID: "a", Clk: agent.ClockFunc(time.Now)}
	token := strings.Repeat("s", 32)
	hub := gateway.NewHub(gateway.Config{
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
			state, err := db.ManagedSession(ctx, "t", id)
			return state.Status == "RECOVERING", err
		},
	}, db, func(id string) (gateway.RunnerLink, gateway.RunnerSource) {
		m := runtime.Mesh(id)
		if m == nil {
			return nil, nil
		}
		return m, m
	}, nil, nil)
	defer hub.Close()
	model := sessions.Model{Revision: "fake@1", SLO: "test", Memory: "bounded", Pool: "p", Zone: "z", Transport: "ws", PriceVersion: 1, Profile: admission.Profile{Key: "fake-1", GPUClass: "fake", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 10, PauseCapable: true}}
	handler, err := sessions.NewHandler(sessions.Config{Authority: db, Launcher: controller, AgentID: "a", HostID: "h", Realtime: gateway.NewTerminus(hub, nil), Policies: []sessions.Policy{{TenantID: "t", Token: token, Models: map[string]sessions.Model{"fake": model}}, {TenantID: "other", Token: strings.Repeat("o", 32), Models: map[string]sessions.Model{"fake": model}}}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	request := func(method, path, body string) map[string]string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var result map[string]string
		if err = json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 {
			t.Fatal(resp.StatusCode, result)
		}
		return result
	}
	if got := request("POST", "/v1/sessions", `{"id":"stream","model":"fake"}`); got["status"] != "ACTIVE" {
		t.Fatal(got)
	}
	active, err := db.ManagedSessions(ctx, "a")
	if err != nil || len(active) != 1 {
		t.Fatal(active, err)
	}
	id := active[0].Intent.Request.Placement.SessionID
	mesh := runtime.Mesh(id)
	if mesh == nil {
		t.Fatal("no process")
	}
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	_ = request("POST", "/v1/sessions", `{"id":"stream","model":"fake"}`)
	if mesh != runtime.Mesh(id) {
		t.Fatal("retry replaced Python process")
	}
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/legacy-realtime/stream"
	// Rejected before upgrade, not merely after opening an unauthorized socket.
	if conn, response, err := websocket.Dial(ctx, wsURL, nil); err == nil {
		_ = conn.CloseNow()
		t.Fatal("unauthenticated upgrade")
	} else if response == nil || response.StatusCode != 401 {
		t.Fatal(response, err)
	}
	if conn, response, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("o", 32)}}}); err == nil {
		_ = conn.CloseNow()
		t.Fatal("cross-tenant upgrade")
	} else if response == nil || response.StatusCode != 404 {
		t.Fatal(response, err)
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	generate := func() {
		t.Helper()
		for _, frame := range []string{`{"type":"input_audio_buffer.append","audio":"AA=="}`, `{"type":"input_audio_buffer.commit"}`} {
			if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var event map[string]any
			if err = json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event["type"] == "response.output_audio.delta" {
				return
			}
		}
	}
	generate()
	// Extend before expiry, then cross the original child deadline and verify live streaming.
	original, err := db.Current(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(original.ExpiresAt.Add(-500 * time.Millisecond)))
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(original.ExpiresAt.Add(100 * time.Millisecond)))
	generate()
	if err = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"session.resume","last_acked_seq":0}`)); err != nil {
		t.Fatal(err)
	}
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var event map[string]any
		_ = json.Unmarshal(raw, &event)
		if event["type"] == "session.taken_over" {
			break
		}
	}
	beforeResume, err := db.Fleet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := conn
	fresh, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.CloseNow() }()
	encoded, _ := json.Marshal(map[string]any{"type": "session.resume", "resume_token": token, "last_acked_seq": 0})
	if err = fresh.Write(ctx, websocket.MessageText, encoded); err != nil {
		t.Fatal(err)
	}
	_, raw, err := fresh.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var failed map[string]any
	if err = json.Unmarshal(raw, &failed); err != nil || failed["type"] != "session.state_lost" {
		t.Fatal("failed handoff claimed success", string(raw), err)
	}
	pending, err := db.ManagedSession(ctx, "t", id)
	if err != nil || pending.Status != "RECOVERING" || pending.Intent.Receipt.Epoch.Epoch != 2 {
		t.Fatal("failed handoff not durable", pending, err)
	}
	held, err := db.Fleet(ctx)
	if err != nil || !reflect.DeepEqual(beforeResume, held) {
		t.Fatal("failed handoff released capacity", err)
	}
	_ = fresh.CloseNow()
	retry, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}}})
	if err != nil {
		t.Fatal("pending handoff not reconnectable", err)
	}
	defer func() { _ = retry.CloseNow() }()
	if err = retry.Write(ctx, websocket.MessageText, encoded); err != nil {
		t.Fatal(err)
	}
	_, raw, err = retry.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fresh = retry
	var resumed map[string]any
	if err = json.Unmarshal(raw, &resumed); err != nil || resumed["type"] != "session.resumed" || resumed["lease_epoch"] != float64(2) {
		t.Fatal(string(raw), err)
	}
	for {
		_, raw, err = fresh.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var event map[string]any
		_ = json.Unmarshal(raw, &event)
		if event["type"] == "response.output_audio.delta" {
			t.Fatal("unheard audio replayed")
		}
		if event["type"] == "response.done" && event["reason"] == "resume_unplayed_output" {
			break
		}
	}
	afterResume, err := db.Fleet(ctx)
	if err != nil || !reflect.DeepEqual(beforeResume, afterResume) {
		t.Fatal("resume changed capacity", err)
	}
	if runtime.Mesh(id) != mesh {
		t.Fatal("resume replaced process")
	}
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal("new epoch could not be adopted", err)
	}
	if err = db.Release(ctx, id, "t", active[0].Intent.Request.OwnerRunner, 1, true, time.Now()); !errors.Is(err, directory.ErrNotOwner) {
		t.Fatal("stale epoch released capacity", err)
	}
	_ = old.CloseNow()
	conn = fresh
	generate()
	if got := request("DELETE", "/v1/sessions/stream", ""); got["status"] != "CLOSED" {
		t.Fatal(got)
	}
	select {
	case <-mesh.Done():
	case <-ctx.Done():
		t.Fatal("Python not reaped")
	}
	fleet, err := db.Fleet(ctx)
	if err != nil || len(fleet.Reservations) != 0 {
		t.Fatal(fleet, err)
	}
	if err = mesh.Tick(ctx); !errors.Is(err, gateway.ErrLinkClosed) {
		t.Fatal(err)
	}
}
