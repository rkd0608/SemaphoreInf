package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// admissionFixture is one single-slot echo replica behind a gateway with no fixed queue
// timeout (ADR-090).
type admissionFixture struct {
	t      *testing.T
	ctx    context.Context
	s      *Store
	g      *Gateway
	agent  Member
	tenant string
	app    string
}

func newAdmissionFixture(t *testing.T, reaction time.Duration) *admissionFixture {
	t.Helper()
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := &admissionFixture{t: t, ctx: ctx, s: s, tenant: "outlook-test", app: spec.Name}
	if _, err := s.CreateTenant(ctx, f.tenant); err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(spec)
	if f.agent, err = s.Join(ctx, KindAgent, "outlook-agent", "local", time.Minute); err != nil {
		t.Fatal(err)
	}
	r := Replica{ID: "r1", App: spec.Name, SpecSHA256: digest, Endpoint: "http://localhost:9999/echo", Capacity: 1}
	if err := s.AddReplica(ctx, f.agent, r, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, f.agent, "r1", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, f.tenant, spec.Name, data, digest, nil); err != nil {
		t.Fatal(err)
	}
	if f.g, err = NewGateway(ctx, GatewayConfig{Store: s, ID: "outlook-gw", TTL: time.Minute, ScaleReaction: reaction}); err != nil {
		t.Fatal(err)
	}
	return f
}

// recycle moves the only replica from ready through draining into recycling, emptied.
func (f *admissionFixture) recycle() {
	f.t.Helper()
	if err := f.s.Transition(f.ctx, f.agent, "r1", StateReady, StateDraining); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_replicas SET held=0 WHERE replica_id='r1'`); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.Transition(f.ctx, f.agent, "r1", StateDraining, StateRecycling); err != nil {
		f.t.Fatal(err)
	}
}

func (f *admissionFixture) refusal(err error) *appcontrol.CapacityRefusal {
	f.t.Helper()
	var refusal *appcontrol.CapacityRefusal
	if !errors.As(err, &refusal) || !errors.Is(err, appcontrol.ErrCapacity) || refusal.RetryAfter < time.Second {
		f.t.Fatalf("want a capacity refusal with an estimate, got %v", err)
	}
	return refusal
}

func TestPgAdmissionWaitsForARecycleLongerThanTheOldTimeout(t *testing.T) {
	f := newAdmissionFixture(t, time.Second)
	if _, err := f.g.Acquire(f.ctx, f.tenant, f.app); err != nil {
		t.Fatal(err)
	}
	// The only replica recycles for 3 s, longer than the old fixed 2 s queue timeout.
	f.recycle()
	go func() {
		time.Sleep(3 * time.Second)
		_ = f.s.Transition(context.Background(), f.agent, "r1", StateRecycling, StateReady)
	}()
	started := time.Now()
	if _, err := f.g.Acquire(f.ctx, f.tenant, f.app); err != nil {
		t.Fatalf("session refused while its capacity was recycling: %v", err)
	}
	if waited := time.Since(started); waited < 2500*time.Millisecond {
		t.Fatalf("admitted after %v, before the recycle finished", waited)
	}
}

func TestPgAdmissionRefusesPromptlyWhenNoCapacityIsComing(t *testing.T) {
	f := newAdmissionFixture(t, 300*time.Millisecond)
	if _, err := f.g.Acquire(f.ctx, f.tenant, f.app); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err := f.g.Acquire(f.ctx, f.tenant, f.app)
	if f.refusal(err).Code != appcontrol.CapacityBusy {
		t.Fatalf("busy refusal code: %v", err)
	}
	if waited := time.Since(started); waited > 1500*time.Millisecond {
		t.Fatalf("refused after %v with nothing coming; want about the reaction window", waited)
	}
}

func TestPgAdmissionHonorsTheClientsDeadline(t *testing.T) {
	f := newAdmissionFixture(t, time.Second)
	f.recycle()
	started := time.Now()
	_, err := f.g.Acquire(appcontrol.WithMaxWait(f.ctx, 500*time.Millisecond), f.tenant, f.app)
	if f.refusal(err).Code != appcontrol.CapacityStarting {
		t.Fatalf("deadline refusal code: %v", err)
	}
	if waited := time.Since(started); waited < 450*time.Millisecond || waited > 1500*time.Millisecond {
		t.Fatalf("refused after %v, want the client's 500 ms", waited)
	}
}

// CM-03, local R4 rehearsal 2026-11-21: with every slot held and nothing coming, a waiter was
// refused after the scale reaction and lost its place to a younger one. A client that states
// its patience now waits in line for a busy slot up to that deadline (ADR-090 amendment).
func TestPgAdmissionWithClientDeadlineWaitsForABusySlot(t *testing.T) {
	f := newAdmissionFixture(t, 300*time.Millisecond)
	first, err := f.g.Acquire(f.ctx, f.tenant, f.app)
	if err != nil {
		t.Fatal(err)
	}
	// The slot stays busy with nothing coming for five reaction windows; then the session ends
	// and the agent recycles the replica (the echo spec restarts after each session).
	go func() {
		time.Sleep(1500 * time.Millisecond)
		ctx := context.Background()
		_ = f.g.Release(ctx, first, "closed", true)
		for range 50 {
			var state string
			_ = f.s.pool.QueryRow(ctx, `SELECT state FROM app_replicas WHERE replica_id='r1'`).Scan(&state)
			switch state {
			case StateDraining:
				_ = f.s.Transition(ctx, f.agent, "r1", StateDraining, StateRecycling)
			case StateRecycling:
				_ = f.s.Transition(ctx, f.agent, "r1", StateRecycling, StateReady)
			case StateReady:
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	started := time.Now()
	if _, err := f.g.Acquire(appcontrol.WithMaxWait(f.ctx, 10*time.Second), f.tenant, f.app); err != nil {
		t.Fatalf("patient session refused while the busy slot was about to free: %v", err)
	}
	if waited := time.Since(started); waited < 1200*time.Millisecond {
		t.Fatalf("admitted after %v, before the slot freed", waited)
	}
}

func TestPgAdmissionBusyAtTheClientsDeadlineSaysBusy(t *testing.T) {
	f := newAdmissionFixture(t, 300*time.Millisecond)
	if _, err := f.g.Acquire(f.ctx, f.tenant, f.app); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err := f.g.Acquire(appcontrol.WithMaxWait(f.ctx, 1200*time.Millisecond), f.tenant, f.app)
	if f.refusal(err).Code != appcontrol.CapacityBusy {
		t.Fatalf("deadline refusal with nothing coming: %v, want %s", err, appcontrol.CapacityBusy)
	}
	if waited := time.Since(started); waited < 1100*time.Millisecond || waited > 2500*time.Millisecond {
		t.Fatalf("refused after %v, want the client's 1.2 s", waited)
	}
}
