package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// recorder is the ordered-observation seam: every protocol-observable side effect appends
// here so tests can assert the refresh→resume-emit ordering (CH-07 observation contract).
type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) addf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, fmt.Sprintf(format, args...))
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

// spyLedger wraps a directory.Ledger to expose refresh ordering as test observables.
// It delegates everything; it only records. The client import stays read-only here too.
type spyLedger struct {
	inner directory.Ledger
	trace *recorder
}

func (s *spyLedger) TryBump(ctx context.Context, sessionID string, expectedEpoch uint64, reason directory.EpochReason, ownerAgent, ownerRunner string, now time.Time) (directory.Epoch, error) {
	s.trace.addf("bump:expected=%d", expectedEpoch)
	return s.inner.TryBump(ctx, sessionID, expectedEpoch, reason, ownerAgent, ownerRunner, now)
}

func (s *spyLedger) Heartbeat(ctx context.Context, sessionID, ownerRunner string, now time.Time) error {
	s.trace.addf("refresh:heartbeat:run=%s", ownerRunner)
	return s.inner.Heartbeat(ctx, sessionID, ownerRunner, now)
}

func (s *spyLedger) Current(ctx context.Context, sessionID string) (directory.Epoch, error) {
	s.trace.addf("read:current")
	return s.inner.Current(ctx, sessionID)
}

func (s *spyLedger) SweepExpired(ctx context.Context, now time.Time) ([]directory.Epoch, error) {
	return s.inner.SweepExpired(ctx, now)
}

// brokenLedger injects consult failures (network partition class, F30/F7) below the sentinels.
type brokenLedger struct {
	directory.Ledger
	err error
}

func (b *brokenLedger) Heartbeat(_ context.Context, _, _ string, _ time.Time) error {
	return b.err
}

// runnerEmitter is the fake runner emission plane: nothing reaches "emit" without passing
// the EmissionGate. This is the exact property CH-07 observes.
type runnerEmitter struct {
	gate   *EmissionGate
	trace  *recorder
	next   uint64
	locked sync.Mutex
}

func (e *runnerEmitter) emit() (EmissionStamp, error) {
	e.locked.Lock()
	stamp, err := e.gate.Admit()
	if err == nil {
		e.trace.addf("emit:seq=%d:epoch=%d", e.next, stamp.LeaseEpoch)
		e.next++
	} else {
		e.trace.addf("emit:refused:%s", err)
	}
	e.locked.Unlock()
	return stamp, err
}

// flushSpy records checkpoint flushes in fence order (F9: fence ⇒ flush ⇒ park).
type flushSpy struct {
	trace *recorder
	fail  error
	mu    sync.Mutex
	calls int
}

func (f *flushSpy) Flush(_ context.Context, sessionID, runnerID string) error {
	f.mu.Lock()
	f.calls++
	f.trace.addf("checkpoint:flush:%s:%s", sessionID, runnerID)
	defer f.mu.Unlock()
	return f.fail
}

// parkSpy records the park step (F9 tail: checkpoint + park).
type parkSpy struct {
	trace *recorder
	mu    sync.Mutex
	calls int
}

func (p *parkSpy) Park(_ context.Context, sessionID, reason string) error {
	p.mu.Lock()
	p.calls++
	p.trace.addf("park:%s:%s", sessionID, reason)
	defer p.mu.Unlock()
	return nil
}

// reviveFixture builds a live epoch-1 lease plus the full observation rig.
type reviveFixture struct {
	clk   *FixedClock
	ledge *spyLedger
	gate  *EmissionGate
	emit  *runnerEmitter
	trace *recorder
	flush *flushSpy
	park  *parkSpy
	rev   *Reviver
}

func newReviveFixture(t *testing.T) *reviveFixture {
	t.Helper()
	clk := NewFixedClock(time.Unix(1700000000, 0))
	mem := directory.NewMemLedger()
	trace := &recorder{}
	ledge := &spyLedger{inner: mem, trace: trace}
	if _, err := mem.TryBump(context.Background(), "sess-1", 0, directory.ReasonSessionCreate, "agent-a", "runner-a", clk.Now()); err != nil {
		t.Fatalf("fixture create lease: %v", err)
	}
	gate := NewEmissionGate("sess-1", "runner-a")
	emit := &runnerEmitter{gate: gate, trace: trace}
	flush := &flushSpy{trace: trace}
	park := &parkSpy{trace: trace}
	return &reviveFixture{
		clk:   clk,
		ledge: ledge,
		gate:  gate,
		emit:  emit,
		trace: trace,
		flush: flush,
		park:  park,
		rev:   &Reviver{Ledger: ledge, Clk: clk, Checkpointer: flush, Park: park},
	}
}

// TestReviveZombieAfterTTLEmitsNothing engages the CH-07 property: a runner paused past its
// lease TTL must refresh FIRST; the refresh fails (directory: lapsed leases STALE even for
// their own owner), so the runner self-fences and ZERO emissions flow into the old epoch.
// Emissions attempted before AND after the fence are refused (injected clock, no sleeps).
func TestReviveZombieAfterTTLEmitsNothing(t *testing.T) {
	t.Parallel()
	fx := newReviveFixture(t)
	ctx := context.Background()

	if _, err := fx.emit.emit(); err == nil {
		t.Fatalf("pre-revive emission must be refused: gate starts closed (I4)")
	}
	if _, err := fx.emit.emit(); err == nil {
		t.Fatalf("second pre-revive emission must be refused")
	}

	// The GC pause: sim time jumps past the lease TTL while the runner believes it lives.
	fx.clk.Advance(directory.DefaultLeaseTTL + time.Second)

	res, err := fx.rev.Revive(ctx, SessionRef{SessionID: "sess-1", RunnerID: "runner-a"}, fx.gate)
	if err != nil {
		t.Fatalf("revive returned unexpected infra error: %v", err)
	}
	if res.Outcome != ReviveFenced {
		t.Fatalf("outcome = %v, want fenced", res.Outcome)
	}
	if res.Reason != ReasonStaleEpoch {
		t.Fatalf("fence reason = %q, want %q", res.Reason, ReasonStaleEpoch)
	}

	// The property: ZERO post-revive emissions into the old epoch, no matter how many
	// attempts the revived zombie makes.
	for i := range 5 {
		if stamp, err := fx.emit.emit(); err == nil {
			t.Fatalf("attempt %d emitted under stamp %+v after fence", i, stamp)
		}
	}

	// Order observation: refresh happened first; the fence then flushed the checkpoint
	// BEFORE parking (F9 chain); every later admission attempt is refused with the
	// fenced reason. No emit event may ever appear.
	events := fx.trace.all()
	refresh := indexOf(events, prefix("refresh:heartbeat"))
	flushEv := indexOf(events, prefix("checkpoint:flush"))
	parkEv := indexOf(events, prefix("park:"))
	fencedRefusal := indexOf(events, literal("emit:refused:emission gated: fenced (stale_epoch)"))
	notRefreshedRefusal := indexOf(events, literal("emit:refused:emission gated: lease not refreshed"))
	switch {
	case refresh < 0:
		t.Fatalf("no refresh observable in trace: %v", events)
	case notRefreshedRefusal < 0 || notRefreshedRefusal > refresh:
		t.Fatalf("pre-revive refusal must precede the refresh: %v", events)
	case flushEv < refresh:
		t.Fatalf("checkpoint flush must follow the refresh: %v", events)
	case parkEv < flushEv:
		t.Fatalf("park must follow flush (F9 chain): %v", events)
	case fencedRefusal < parkEv:
		t.Fatalf("fenced refusals must appear after the park: %v", events)
	case countPrefix(events, "emit:seq=") != 0:
		t.Fatalf("emissions leaked into old epoch: %v", events)
	}
	if got, want := fx.flush.calls, 1; got != want {
		t.Fatalf("checkpoint flush calls = %d, want %d", got, want)
	}
	if got, want := fx.park.calls, 1; got != want {
		t.Fatalf("park calls = %d, want %d", got, want)
	}
	if dropped := fx.gate.Dropped(); dropped != 7 {
		t.Fatalf("dropped refusals = %d, want 7 (2 pre-revive + 5 post-fence)", dropped)
	}
}

func indexOf(xs []string, p func(string) bool) int {
	for i, x := range xs {
		if p(x) {
			return i
		}
	}
	return -1
}

// TestReviveExtendedPermitsEmitOnlyAfterRefresh proves the happy-path ordering: the gate is
// closed until Heartbeat+Current confirm the LIVE lease; the very first admission carries
// the confirmed epoch (not a re-stamped or invented one — I2).
func TestReviveExtendedPermitsEmitOnlyAfterRefresh(t *testing.T) {
	t.Parallel()
	fx := newReviveFixture(t)
	ctx := context.Background()

	if _, err := fx.emit.emit(); err == nil {
		t.Fatalf("emission before refresh must be refused")
	}
	res, err := fx.rev.Revive(ctx, SessionRef{SessionID: "sess-1", RunnerID: "runner-a"}, fx.gate)
	if err != nil || res.Outcome != ReviveExtended {
		t.Fatalf("revive = %+v err=%v, want extended", res, err)
	}
	if res.Lease.Epoch != 1 {
		t.Fatalf("confirmed lease epoch = %d, want 1 (extension keeps the epoch, I2)", res.Lease.Epoch)
	}
	stamp, err := fx.emit.emit()
	if err != nil {
		t.Fatalf("post-refresh emission refused: %v", err)
	}
	if stamp.LeaseEpoch != 1 || stamp.RunnerID != "runner-a" {
		t.Fatalf("stamp = %+v, want epoch 1 by runner-a", stamp)
	}

	// Order: refresh:heartbeat → read:current → emit. Emission strictly after both.
	events := fx.trace.all()
	if i, j := indexOf(events, prefix("emit:seq=0")), indexOf(events, literal("read:current")); i < j {
		t.Fatalf("emit precedes the ownership read: %v", events)
	}
	if i := indexOf(events, prefix("refresh:heartbeat")); i > indexOf(events, prefix("emit:seq=0")) {
		t.Fatalf("refresh must precede resume-emit: %v", events)
	}
}

// TestReviveNotOwnerFences covers the takeover signal: another runner won the CAS while this
// unit was paused; revive must fence, never emit under someone else's (or re-bumped) epoch.
func TestReviveNotOwnerFences(t *testing.T) {
	t.Parallel()
	fx := newReviveFixture(t)
	ctx := context.Background()

	// Take the session away: epoch 2 belongs to runner-b on agent-b.
	if _, err := fx.ledge.inner.TryBump(ctx, "sess-1", 1, directory.ReasonClientResume, "agent-b", "runner-b", fx.clk.Now()); err != nil {
		t.Fatalf("takeover bump: %v", err)
	}
	res, err := fx.rev.Revive(ctx, SessionRef{SessionID: "sess-1", RunnerID: "runner-a"}, fx.gate)
	if err != nil {
		t.Fatalf("revive: %v", err)
	}
	if res.Outcome != ReviveFenced || res.Reason != ReasonNotOwner {
		t.Fatalf("want fenced/not_owner, got %+v", res)
	}
	if _, err := fx.emit.emit(); err == nil {
		t.Fatalf("post-takeover emission must be refused")
	}
	if n := countPrefix(fx.trace.all(), "emit:seq="); n != 0 {
		t.Fatalf("%d emissions leaked after takeover", n)
	}
}

// TestReviveUnknownSessionFences is the honest path when the session is gone.
func TestReviveUnknownSessionFences(t *testing.T) {
	t.Parallel()
	fx := newReviveFixture(t)

	gate := NewEmissionGate("sess-void", "runner-a")
	em := &runnerEmitter{gate: gate, trace: fx.trace}
	res, err := fx.rev.Revive(context.Background(), SessionRef{SessionID: "sess-void", RunnerID: "runner-a"}, gate)
	if err != nil {
		t.Fatalf("revive: %v", err)
	}
	if res.Outcome != ReviveFenced || res.Reason != ReasonUnknownSession {
		t.Fatalf("want fenced/unknown_session, got %+v", res)
	}
	if _, err := em.emit(); err == nil {
		t.Fatalf("emission into unknown session must be refused")
	}
}

// TestReviveConsultFailureFailsClosed pins the no-local-trust posture: when the directory
// cannot be reached, there is NO proof of liveness, so the only safe move is fence (I4);
// the method must never "optimistically" open the gate on a failed consult (F30/F7 classes).
func TestReviveConsultFailureFailsClosed(t *testing.T) {
	t.Parallel()
	clk := NewFixedClock(time.Unix(1, 0))
	gate := NewEmissionGate("sess-x", "runner-a")
	rev := &Reviver{
		Ledger: &brokenLedger{err: errors.New("grpc: unavailable")}, Clk: clk,
		Checkpointer: &flushSpy{trace: &recorder{}}, Park: &parkSpy{trace: &recorder{}},
	}
	res, err := rev.Revive(context.Background(), SessionRef{SessionID: "sess-x", RunnerID: "runner-a"}, gate)
	if err != nil {
		t.Fatalf("fence decision itself is not an error: %v", err)
	}
	if res.Outcome != ReviveFenced || res.Reason != ReasonConsultFailed {
		t.Fatalf("want fenced/consult_failed, got %+v", res)
	}
	em := &runnerEmitter{gate: gate, trace: &recorder{}}
	if _, err := em.emit(); err == nil {
		t.Fatalf("emission after failed consult must be refused (fail-closed)")
	}
	if dropped := gate.Dropped(); dropped != 1 {
		t.Fatalf("refusals must be counted, got %d", dropped)
	}
}

// takeoverLedger simulates a CAS bump landing BETWEEN the runner's heartbeat and its epoch
// read (the exact race a strike-through revive must not lose).
type takeoverLedger struct {
	directory.Ledger
	inner *directory.MemLedger
}

func (t *takeoverLedger) Heartbeat(ctx context.Context, sessionID, ownerRunner string, now time.Time) error {
	return t.inner.Heartbeat(ctx, sessionID, ownerRunner, now) // refresh wins
}

func (t *takeoverLedger) Current(ctx context.Context, sessionID string) (directory.Epoch, error) {
	cur, _ := t.inner.Current(ctx, sessionID)
	// Someone CAS-bumps to epoch 2 for runner-b before the runner's read resolves.
	if _, err := t.inner.TryBump(ctx, sessionID, cur.Epoch, directory.ReasonClientResume, "agent-b", "runner-b", NewFixedClock(time.Unix(1, 0)).Now().Add(time.Second)); err != nil {
		return directory.Epoch{}, fmt.Errorf("injected takeover bump: %w", err)
	}
	return t.inner.Current(ctx, sessionID)
}

// TestReviveOwnerChangedMidConsultFences asserts the mid-consult takeover defense: heartbeat
// success alone must never open the gate; the owner re-check catches the reassignment and
// the runner fences without ever stamping epoch 2 (I1).
func TestReviveOwnerChangedMidConsultFences(t *testing.T) {
	t.Parallel()
	clk := NewFixedClock(time.Unix(1, 0))
	mem := directory.NewMemLedger()
	_, _ = mem.TryBump(context.Background(), "sess-race", 0, directory.ReasonSessionCreate, "agent-a", "runner-a", clk.Now())
	gate := NewEmissionGate("sess-race", "runner-a")
	trace := &recorder{}
	rev := &Reviver{
		Ledger:       &takeoverLedger{Ledger: mem, inner: mem},
		Clk:          clk,
		Checkpointer: &flushSpy{trace: trace},
		Park:         &parkSpy{trace: trace},
	}
	res, err := rev.Revive(context.Background(), SessionRef{SessionID: "sess-race", RunnerID: "runner-a"}, gate)
	if err != nil {
		t.Fatalf("revive: %v", err)
	}
	if res.Outcome != ReviveFenced || res.Reason != ReasonOwnerChanged {
		t.Fatalf("want fenced/owner_changed, got %+v", res)
	}
	em := &runnerEmitter{gate: gate, trace: trace}
	for range 3 {
		if stamp, aerr := em.emit(); aerr == nil {
			t.Fatalf("emitted %+v after mid-consult takeover", stamp)
		}
	}
	if memcur, _ := mem.Current(context.Background(), "sess-race"); memcur.Epoch != 2 {
		t.Fatalf("epoch bookkeeping drifted: %+v", memcur)
	}
}

// TestReviveConcurrentEmissionsNeverLeakOnFence is the race test: a revived-then-fenced unit
// hammered by emitters concurrently must show ZERO accepted emissions after the fence
// (plan 05 §2 race discipline; -race in CI keeps the mutex coverage honest).
func TestReviveConcurrentEmissionsNeverLeakOnFence(t *testing.T) {
	t.Parallel()
	fx := newReviveFixture(t)
	fx.clk.Advance(directory.DefaultLeaseTTL + 2*time.Second)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := fx.emit.emit(); err != nil {
					return
				}
			}
		}()
	}
	res, err := fx.rev.Revive(context.Background(), SessionRef{SessionID: "sess-1", RunnerID: "runner-a"}, fx.gate)
	if err != nil {
		t.Fatalf("revive: %v", err)
	}
	close(stop)
	wg.Wait()
	if res.Outcome != ReviveFenced {
		t.Fatalf("zombie revive must fence, got %+v", res)
	}
	for _, ev := range fx.trace.all() {
		if strings.HasPrefix(ev, "emit:seq=") {
			t.Fatalf("post-TTL zombie emitted without a refreshed lease: %s", ev)
		}
	}
}

// TestEmissionGateFencedNeverReopens guards the permanent-fence semantics and the I2
// downgrade veto at the gate (defense in depth vs stale reads racing reassignment).
func TestEmissionGateFencedNeverReopens(t *testing.T) {
	t.Parallel()
	g := NewEmissionGate("s", "r")
	g.Open(3)
	if stamp, err := g.Admit(); err != nil || stamp.LeaseEpoch != 3 {
		t.Fatalf("admit = %+v err=%v, want epoch 3", stamp, err)
	}
	g.Open(2) // downgrade: stale-read defense (I2)
	if stamp, err := g.Admit(); err != nil || stamp.LeaseEpoch != 3 {
		t.Fatalf("downgrade must be refused; now admit = %+v err=%v", stamp, err)
	}
	g.Fenced(ReasonOwnerChanged)
	if _, err := g.Admit(); err == nil {
		t.Fatalf("admission after fence must fail")
	}
	g.Open(4) // fenced gates stay shut regardless of epoch
	if _, err := g.Admit(); err == nil {
		t.Fatalf("fenced gate reopened — invariant violation")
	}
}

func prefix(p string) func(string) bool {
	return func(s string) bool { return strings.HasPrefix(s, p) }
}

func literal(l string) func(string) bool {
	return func(s string) bool { return s == l }
}

func countPrefix(xs []string, p string) int {
	n := 0
	for _, x := range xs {
		if strings.HasPrefix(x, p) {
			n++
		}
	}
	return n
}
