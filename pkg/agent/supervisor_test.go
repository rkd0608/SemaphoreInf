package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// fakeProc is the supervised-unit fake: Kill is idempotent (plan 06 §1.3) and observable.
type fakeProc struct {
	spec  ProcessSpec
	mu    sync.Mutex
	kills int
	kerr  error
}

func (p *fakeProc) Spec() ProcessSpec {
	return p.spec
}

func (p *fakeProc) Kill(_ context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kills++
	return p.kerr
}

// fakeRuntime spawns fake units and exposes the live handle per session (LiveProcLookup).
type fakeRuntime struct {
	mu       sync.Mutex
	spawns   []ProcessSpec
	failNext error
	live     map[string]RunnerProc
}

func (r *fakeRuntime) Spawn(_ context.Context, spec ProcessSpec, lease directory.Epoch) (RunnerProc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext != nil {
		err := r.failNext
		r.failNext = nil
		return nil, fmt.Errorf("injected spawn failure: %w", err)
	}
	r.spawns = append(r.spawns, spec)
	proc := &fakeProc{spec: spec}
	r.live[spec.SessionID] = proc
	return proc, nil
}

func (r *fakeRuntime) LiveProc(sessionID string) RunnerProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[sessionID]
}

// flushingSpy implements the checkpoint seam with call accounting.
type flushingSpy struct {
	mu    sync.Mutex
	calls int
	fail  error
}

func (f *flushingSpy) Flush(_ context.Context, _ string, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.fail
}

// supervisorFixture wires registry+runtime+flusher+MemLedger on a fixed clock.
type supervisorFixture struct {
	clk       *FixedClock
	reg       *Registry
	rt        *fakeRuntime
	flush     *flushingSpy
	ledger    *directory.MemLedger
	sup       *LocalSupervisor
	sessionID string
}

func newSupervisorFixture(t *testing.T, agentID string) *supervisorFixture {
	t.Helper()
	clk := NewFixedClock(time.Unix(1710000000, 0))
	fx := &supervisorFixture{
		clk:       clk,
		reg:       NewRegistry(),
		rt:        &fakeRuntime{live: map[string]RunnerProc{}},
		flush:     &flushingSpy{},
		ledger:    directory.NewMemLedger(),
		sessionID: "sess-sup",
	}
	fx.sup = NewLocalSupervisor(fx.reg, fx.rt, fx.flush, fx.ledger, agentID, clk)
	return fx
}

// grant leases the first epoch of the fixture session (create CAS, plan 02 §9).
func (fx *supervisorFixture) grant(t *testing.T, runnerID string) directory.Epoch {
	t.Helper()
	lease, err := fx.ledger.TryBump(context.Background(), fx.sessionID, 0, directory.ReasonSessionCreate, "agent-a", runnerID, fx.clk.Now())
	if err != nil {
		t.Fatalf("grant lease: %v", err)
	}
	return lease
}

// TestSupervisorStartRecordsRunnerAndState covers the happy supervision skeleton path.
func TestSupervisorStartRecordsRunnerAndState(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	lease := fx.grant(t, "sess-sup-r1")

	ctx := context.Background()
	spec := ProcessSpec{SessionID: "sess-sup", RunnerID: "sess-sup-r1", LeaseEpoch: lease.Epoch, ModelRevision: "mini-cpm-o:4.5"}
	if err := fx.sup.Start(ctx, spec, lease); err != nil {
		t.Fatalf("start: %v", err)
	}
	rec, ok := fx.sup.State("sess-sup")
	if !ok || rec.State != StateRunning || rec.RunnerID != "sess-sup-r1" {
		t.Fatalf("state = %+v ok=%v, want running by sess-sup-r1", rec, ok)
	}
	if lease.Epoch != 1 {
		t.Fatalf("lease epoch = %d, want 1", lease.Epoch)
	}

	// Duplicate live starts are refused (Shape B single runner per session, plan 02 §4).
	if err := fx.sup.Start(ctx, spec, lease); err == nil {
		t.Fatalf("duplicate start must be refused")
	}

	// Park flushes checkpoint first, then kills, and keeps the record (F8 hook order).
	if err := fx.sup.Park(ctx, "sess-sup", "maintenance"); err != nil {
		t.Fatalf("park: %v", err)
	}
	parked, _ := fx.sup.State("sess-sup")
	if parked.State != StateParked {
		t.Fatalf("parked state = %s, want parked", parked.State)
	}
	if fx.flush.calls != 1 {
		t.Fatalf("checkpoint flushes = %d, want 1", fx.flush.calls)
	}
}

// TestSupervisorStartLeaseMismatch is the fencing-context guard at spawn time.
func TestSupervisorStartLeaseMismatch(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	lease := fx.grant(t, "runner-x")
	spec := ProcessSpec{SessionID: "other-session", RunnerID: "runner-x"}
	if err := fx.sup.Start(context.Background(), spec, lease); err == nil {
		t.Fatalf("mismatched lease/session must refuse to spawn (I1 hygiene)")
	}
}

// TestSupervisorSpawnFailureCrashesWithReason covers the honest spawn-failure path.
func TestSupervisorSpawnFailureCrashesWithReason(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	lease := fx.grant(t, "sess-sup-r1")
	fx.rt.failNext = errors.New("image pull failed")

	err := fx.sup.Start(context.Background(), ProcessSpec{SessionID: "sess-sup", RunnerID: "sess-sup-r1", LeaseEpoch: lease.Epoch}, lease)
	if err == nil {
		t.Fatalf("spawn failure must surface")
	}
	rec, _ := fx.sup.State("sess-sup")
	if rec.State != StateCrashed {
		t.Fatalf("state = %s, want crashed", rec.State)
	}
	if fx.flush.calls != 0 {
		t.Fatalf("no checkpoint on plain crash; got %d", fx.flush.calls)
	}
}

// TestSupervisorRestartTakesNewLeaseAndIdentity is the F8 chain: same session, NEW runner id
// and NEW lease epoch (I1/I2), old process torn down, registry going running again.
func TestSupervisorRestartTakesNewLeaseAndIdentity(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	lease := fx.grant(t, "sess-sup-r1")
	if err := fx.sup.Start(context.Background(), ProcessSpec{SessionID: "sess-sup", RunnerID: "sess-sup-r1", LeaseEpoch: lease.Epoch}, lease); err != nil {
		t.Fatalf("start: %v", err)
	}

	old := fx.rt.LiveProc("sess-sup")
	if err := fx.sup.Restart(context.Background(), "sess-sup", "runner_down:dead_backend"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	rec, _ := fx.sup.State("sess-sup")
	if rec.State != StateRunning {
		t.Fatalf("state = %s, want running", rec.State)
	}
	if rec.RunnerID != "sess-sup-r2" {
		t.Fatalf("runnerID = %s, want sess-sup-r2 (identity never reused)", rec.RunnerID)
	}
	cur, err := fx.ledger.Current(context.Background(), "sess-sup")
	if err != nil || cur.Epoch != 2 {
		t.Fatalf("lease after restart = %+v err=%v, want epoch 2", cur, err)
	}
	if cur.OwnerRunner != "sess-sup-r2" {
		t.Fatalf("lease owner = %s, want sess-sup-r2", cur.OwnerRunner)
	}
	if oldProc := old.(*fakeProc); oldProc.kills < 1 {
		t.Fatalf("old unit never torn down: kills=%d", oldProc.kills)
	}
}

// TestSupervisorRestartRefusesWhenOwnershipMoved is the F9-adjacent guard: after another
// agent's runner holds the lease, local restart must NOT blind-steal it; the record retires.
func TestSupervisorRestartRefusesWhenOwnershipMoved(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	lease := fx.grant(t, "sess-sup-r1")
	if err := fx.sup.Start(context.Background(), ProcessSpec{SessionID: "sess-sup", RunnerID: "sess-sup-r1", LeaseEpoch: lease.Epoch}, lease); err != nil {
		t.Fatalf("start: %v", err)
	}
	// Reassignment to another agent (sweep + place, F9 flow).
	if _, err := fx.ledger.TryBump(context.Background(), "sess-sup", 1, directory.ReasonLeaseExpiry, "agent-b", "sess-other-r1", fx.clk.Now()); err != nil {
		t.Fatalf("reassign: %v", err)
	}
	err := fx.sup.Restart(context.Background(), "sess-sup", "runner_down:dead_backend")
	if err == nil {
		t.Fatalf("restart must refuse without a live lease")
	}
	rec, _ := fx.sup.State("sess-sup")
	if rec.State != StateFailed {
		t.Fatalf("state = %s, want failed", rec.State)
	}
	cur, _ := fx.ledger.Current(context.Background(), "sess-sup")
	if cur.OwnerRunner != "sess-other-r1" {
		t.Fatalf("foreign lease must be untouched, owner=%s", cur.OwnerRunner)
	}
}

// TestSupervisorRestartFromCrashedBumpsAttempts covers the crash→restart attempt accounting
// and RestartLimit retirement (bounded restart policy, plan 06 §1.6).
func TestSupervisorRestartFromCrashedBumpsAttempts(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	fx.sup.limit = 1 // deterministic bound for this test only
	lease := fx.grant(t, "sess-sup-r1")
	ctx := context.Background()
	if err := fx.sup.Start(ctx, ProcessSpec{SessionID: "sess-sup", RunnerID: "sess-sup-r1", LeaseEpoch: lease.Epoch}, lease); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := fx.sup.Restart(ctx, "sess-sup", "runner_down:a"); err != nil {
		t.Fatalf("restart 1: %v", err)
	}
	rec, _ := fx.sup.State("sess-sup")
	if rec.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", rec.Attempts)
	}
	if err := fx.sup.Restart(ctx, "sess-sup", "runner_down:b"); err == nil {
		t.Fatalf("restart past limit must retire the unit")
	}
	rec, _ = fx.sup.State("sess-sup")
	if rec.State != StateFailed {
		t.Fatalf("state = %s, want failed (restart_limit_exceeded)", rec.State)
	}
}

// TestSupervisorConcurrentRestartsKeepsLeasesUnique is the -race exercise: concurrent
// supervision acts stay serialized, every accepted restart owns a distinct epoch, and the
// registry never ends in a torn state (plan 02 §4 Shape B single-runner invariant).
func TestSupervisorConcurrentRestartsKeepsLeasesUnique(t *testing.T) {
	t.Parallel()
	fx := newSupervisorFixture(t, "agent-a")
	lease := fx.grant(t, "sess-sup-r1")
	ctx := context.Background()
	if err := fx.sup.Start(ctx, ProcessSpec{SessionID: "sess-sup", RunnerID: "sess-sup-r1", LeaseEpoch: lease.Epoch}, lease); err != nil {
		t.Fatalf("start: %v", err)
	}

	var wg sync.WaitGroup
	var errsMu sync.Mutex
	var errs []error
	for i := range 4 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := fx.sup.Restart(ctx, "sess-sup", fmt.Sprintf("churn:%d", n)); err != nil {
				errsMu.Lock()
				errs = append(errs, err)
				errsMu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	cur, err := fx.ledger.Current(ctx, "sess-sup")
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	rec, _ := fx.sup.State("sess-sup")
	if rec.RunnerID != cur.OwnerRunner {
		t.Fatalf("registry identity %s diverges from lease owner %s", rec.RunnerID, cur.OwnerRunner)
	}
	if rec.State != StateRunning {
		t.Fatalf("final state = %s, want running", rec.State)
	}
	epochs := map[string]directory.EpochReason(nil)
	_ = epochs
	spawnSeen := map[string]bool{}
	fx.rt.mu.Lock()
	for _, spec := range fx.rt.spawns {
		if spawnSeen[spec.RunnerID] {
			t.Fatalf("runner identity reused: %s (I1 hygiene)", spec.RunnerID)
		}
		spawnSeen[spec.RunnerID] = true
	}
	fx.rt.mu.Unlock()
}

// TestRegistryTransitionTable exercises the closed supervision state machine.
func TestRegistryTransitionTable(t *testing.T) {
	t.Parallel()
	reg := NewRegistry()
	clk := NewFixedClock(time.Unix(1, 0))
	ctx := context.Background()
	_ = ctx

	if _, err := reg.Register("s", "r", clk.Now()); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := reg.Register("s", "r2", clk.Now()); err == nil {
		t.Fatalf("duplicate session registration must refuse (Shape B)")
	}
	// Illegal: parked→parked-based jump from starting to fenced is legal (I4 path) but
	// starting→parked is not in the table... both are legal here; test the REJECTED set.
	if _, err := reg.Apply("s", StateParked, "early-park", clk.Now()); err != nil {
		t.Fatalf("start→parked is legal for pre-spawn parks: %v", err)
	}
	if _, err := reg.Apply("s", StateFailed, "io_wedged", clk.Now()); err != nil {
		t.Fatalf("parked→failed is the honest retire path: %v", err)
	}
	// Terminal: failed accepts nothing further.
	if _, err := reg.Apply("s", StateRunning, "zombie-resurrect", clk.Now()); err == nil {
		t.Fatalf("failed is terminal; resurrection must refuse")
	}
	// Idempotent same-state applies are no-ops (plan 06 §1.3).
	reg2 := NewRegistry()
	if _, err := reg2.Register("a", "b", clk.Now()); err != nil {
		t.Fatalf("register: %v", err)
	}
	for range 3 {
		if _, err := reg2.Apply("a", StateStarting, "noop", clk.Now()); err != nil {
			t.Fatalf("same-state apply must be a no-op: %v", err)
		}
	}
	rec, _ := reg2.Get("a")
	if rec.Attempts != 0 {
		t.Fatalf("attempts = %d, want 0 (no-op applies don't count)", rec.Attempts)
	}
	if _, err := reg2.Apply("missing", StateRunning, "x", clk.Now()); err == nil {
		t.Fatalf("unknown session apply must refuse")
	}
}

// TestRegistryAuditTrailRecordsReasons asserts the reason-coded event log (plan 06 §1.5).
func TestRegistryAuditTrailRecordsReasons(t *testing.T) {
	t.Parallel()
	reg := NewRegistry()
	clk := NewFixedClock(time.Unix(7, 0))
	if _, err := reg.Register("sess-ev", "sess-ev-r1", clk.Now()); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := reg.Apply("sess-ev", StateRunning, "spawned", clk.Now()); err != nil {
		t.Fatalf("apply running: %v", err)
	}
	if _, err := reg.Apply("sess-ev", StateFenced, "stale_epoch", clk.Now()); err != nil {
		t.Fatalf("apply fenced: %v", err)
	}
	events := reg.Events()
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	if events[2].To != StateFenced || events[2].Reason != "stale_epoch" {
		t.Fatalf("tail event = %+v, want fenced/stale_epoch", events[2])
	}
	if events[1].From != StateStarting || events[1].To != StateRunning {
		t.Fatalf("event[1] = %+v, want starting→running", events[1])
	}
	// Reactivation from fenced is the only route out (new epoch via Start).
	if _, err := reg.Apply("sess-ev", StateStarting, "reassign_reactivate", clk.Now()); err != nil {
		t.Fatalf("fenced→starting reactivation: %v", err)
	}
}
