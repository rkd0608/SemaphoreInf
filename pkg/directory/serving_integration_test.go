package directory_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/placement"
	"github.com/semaphoreinf/platform/pkg/sessions"
)

// Execution registry deliberately survives controller/HTTP-handler recreation. This is fake
// execution, not evidence of a real model or provider/container adoption implementation.
type fakeExecution struct {
	mu            sync.Mutex
	live          map[string]agent.ProcessSpec
	starts, stops int
	stopFailed    bool
}

func (r *fakeExecution) EnsureReady(_ context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.live[s.SessionID]; ok && old != s {
		return directory.ErrNotOwner
	}
	if _, ok := r.live[s.SessionID]; !ok {
		r.starts++
		r.live[s.SessionID] = s
	}
	return nil
}

func (r *fakeExecution) AdoptOnly(_ context.Context, s agent.ProcessSpec, _ directory.Epoch) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live[s.SessionID] != s {
		return fmt.Errorf("active state lost")
	}
	return nil
}

func (r *fakeExecution) Stop(_ context.Context, s agent.ProcessSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopFailed {
		return fmt.Errorf("stop unconfirmed")
	}
	if old, ok := r.live[s.SessionID]; ok && old != s {
		return directory.ErrNotOwner
	}
	delete(r.live, s.SessionID)
	r.stops++
	return nil
}

func TestPgServingLifecycle(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG required")
	}
	ctx := context.Background()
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
		_, _ = pool.Exec(ctx, `TRUNCATE sessions, session_epochs, session_events, metering_ticks, activation_fleet CASCADE`)
	}()
	if err = db.SeedFleet(ctx, placement.FleetSnapshot{Hosts: []placement.Host{{ID: "h", Pool: "p", Zone: "z", GPUClass: "test", MemoryBytes: 1000, Healthy: true}}}); err != nil {
		t.Fatal(err)
	}
	clock := agent.NewFixedClock(time.Now())
	runtime := &fakeExecution{live: map[string]agent.ProcessSpec{}}
	controller := &agent.ActivationController{Authority: db, Runtime: runtime, AgentID: "a", Clk: clock}
	token := strings.Repeat("a", 32)
	other := strings.Repeat("b", 32)
	model := sessions.Model{Revision: "fake@1", SLO: "test", Memory: "bounded", Pool: "p", Zone: "z", Transport: "ws", PriceVersion: 1, Profile: admission.Profile{Key: "fake-1", GPUClass: "test", Transport: "ws", Measured: true, FixedBytes: 10, SessionP95Bytes: 10, PauseCapable: true}}
	config := sessions.Config{Authority: db, Launcher: controller, AgentID: "a", HostID: "h", Now: clock.Now, Policies: []sessions.Policy{{TenantID: "t1", Token: token, Models: map[string]sessions.Model{"fake": model}}, {TenantID: "t2", Token: other, Models: map[string]sessions.Model{"fake": model}}}}
	h, err := sessions.NewHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body, auth string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := call("POST", "/v1/sessions", `{"id":"one","model":"fake"}`, ""); w.Code != 401 {
		t.Fatal(w)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := call("POST", "/v1/sessions", `{"id":"one","model":"fake"}`, token)
			if w.Code != 200 {
				t.Errorf("create: %d %s", w.Code, w.Body)
			}
		}()
	}
	wg.Wait()
	if runtime.starts != 1 {
		t.Fatalf("duplicate starts: %d", runtime.starts)
	}
	w := call("GET", "/v1/sessions/one", "", token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ACTIVE") {
		t.Fatal(w)
	}
	if w = call("GET", "/v1/sessions/one", "", other); w.Code != 404 {
		t.Fatal("cross tenant read", w)
	}
	if w = call("DELETE", "/v1/sessions/one", "", other); w.Code != 404 {
		t.Fatal("cross tenant close", w)
	}
	// Recreate service/controller while keeping authoritative process registry: adopt, don't restart.
	controller = &agent.ActivationController{Authority: db, Runtime: runtime, AgentID: "a", Clk: clock}
	config.Launcher = controller
	h, err = sessions.NewHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if runtime.starts != 1 {
		t.Fatal("reconcile restarted active state")
	}
	runtime.stopFailed = true
	w = call("DELETE", "/v1/sessions/one", "", token)
	if w.Code != 202 || !strings.Contains(w.Body.String(), "DRAINING") {
		t.Fatal(w)
	}
	fleet, err := db.Fleet(ctx)
	if err != nil || len(fleet.Reservations) != 1 {
		t.Fatal("failed stop freed capacity", fleet, err)
	}
	runtime.stopFailed = false
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	w = call("GET", "/v1/sessions/one", "", token)
	if !strings.Contains(w.Body.String(), "CLOSED") {
		t.Fatal(w)
	}
	if w = call("POST", "/v1/sessions", `{"id":"one","model":"fake"}`, token); w.Code != 409 {
		t.Fatal(w)
	}
	fleet, err = db.Fleet(ctx)
	if err != nil || len(fleet.Reservations) != 0 {
		t.Fatal(fleet, err)
	}
	// Another session with the same client ID is isolated by tenant identity.
	w = call("POST", "/v1/sessions", `{"id":"one","model":"fake"}`, other)
	if w.Code != http.StatusOK {
		t.Fatal(w)
	}
	var response map[string]string
	if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	clock.Advance(directory.DefaultLeaseTTL)
	if err = controller.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	w = call("GET", "/v1/sessions/one", "", other)
	if !strings.Contains(w.Body.String(), "CLOSED") {
		t.Fatal(w)
	}
}
