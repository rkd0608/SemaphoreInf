package directory

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stepClock keeps the shared exerciser deterministic across implementations.
type stepClock struct{ t time.Time }

func newStepClock(start time.Time) *stepClock { return &stepClock{t: start} }

func (c *stepClock) now() time.Time          { return c.t }
func (c *stepClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// testLedgerSemantics is THE invariant exerciser: MemLedger and PgLedger must satisfy identical
// semantics against it (plan 05 §2), so the in-memory implementation used by simulation can never
// drift from the durable production authority (ADR-005).
//
// Invariants asserted (plan 05 §1): I1 single accepted writer per epoch (incl. 32-way race via the
// backing store's UNIQUE constraint), I2 strictly increasing epochs, I4 revive-self-fence signal,
// plus F9: expired ownership stays the stable fencing target until a correct CAS reassigns it.
func testLedgerSemantics(t *testing.T, ctx context.Context, l Ledger, clk *stepClock, pfx string) {
	t.Helper()

	// --- I1/I2: CAS create, stale replay, strictly increasing bump ---
	first, err := l.TryBump(ctx, pfx+"cas", 0, ReasonSessionCreate, "agent-a", "runner-a1", clk.now())
	if err != nil {
		t.Fatalf("first bump: %v", err)
	}
	if first.Epoch != 1 {
		t.Fatalf("want epoch 1, got %d", first.Epoch)
	}

	_, err = l.TryBump(ctx, pfx+"cas", 0, ReasonSessionCreate, "agent-a", "runner-a2", clk.now())
	var stale *StaleEpochError
	if !errors.As(err, &stale) {
		t.Fatalf("replayed create CAS must be stale, got %v", err)
	}
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("errors.Is(ErrStaleEpoch) must hold for a lost CAS (I1)")
	}
	if stale.Current != 1 {
		t.Fatalf("stale.Current = %d, want 1 (machine-readable divergence)", stale.Current)
	}

	second, err := l.TryBump(ctx, pfx+"cas", 1, ReasonClientResume, "agent-b", "runner-b1", clk.now())
	if err != nil {
		t.Fatalf("second bump: %v", err)
	}
	if second.Epoch != 2 {
		t.Fatalf("want epoch 2 (strictly increasing, I2), got %d", second.Epoch)
	}
	if _, err = l.TryBump(ctx, pfx+"cas", 1, ReasonClientResume, "agent-a", "runner-a1", clk.now()); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old-owner replay must be stale even with plausible credentials, got %v", err)
	}

	// Future expected epochs must fail too: CAS requires equality, not merely absence of newer rows.
	if _, err := l.TryBump(ctx, pfx+"cas", 99, ReasonReassign, "a", "r", clk.now()); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("future expected epoch accepted: %v", err)
	}
	if _, err := l.TryBump(ctx, pfx+"unknown-future", 99, ReasonReassign, "a", "r", clk.now()); err == nil {
		t.Fatal("future create epoch accepted")
	}

	// --- Ownership + heartbeat discipline ---
	if _, err := l.TryBump(ctx, pfx+"hb", 0, ReasonSessionCreate, "agent-a", "runner-a1", clk.now()); err != nil {
		t.Fatalf("create hb: %v", err)
	}
	if err := l.Heartbeat(ctx, pfx+"hb", "runner-zombie", clk.now()); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("wrong owner heartbeat = %v, want ErrNotOwner", err)
	}
	if err := l.Heartbeat(ctx, pfx+"hb", "runner-a1", clk.now()); err != nil {
		t.Fatalf("owner heartbeat while alive: %v", err)
	}

	// --- I4: a lapsed lease STALEs even for its own owner → revive must fence-self ---
	clk.advance(DefaultLeaseTTL + time.Second)
	if err := l.Heartbeat(ctx, pfx+"hb", "runner-a1", clk.now()); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("owner heartbeat after TTL = %v, want ErrStaleEpoch (I4)", err)
	}

	// --- F9: fencing target persists after expiry; zombie cannot blind-bump ---
	cur, err := l.Current(ctx, pfx+"hb")
	if err != nil {
		t.Fatalf("current after expiry: %v", err)
	}
	if cur.Epoch != 1 {
		t.Fatalf("fencing target must persist after expiry, got %d", cur.Epoch)
	}
	if _, err = l.TryBump(ctx, pfx+"hb", 0, ReasonSessionCreate, "agent-a", "runner-a1", clk.now()); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("blind-bump after expiry must be stale (expected=0 vs current=1), got %v", err)
	}

	// --- Sweep detection-only + explicit CAS reassignment ---
	if _, err := l.TryBump(ctx, pfx+"sw1", 0, ReasonSessionCreate, "agent-a", "runner-a1", clk.now()); err != nil {
		t.Fatalf("create sw1: %v", err)
	}
	if _, err := l.TryBump(ctx, pfx+"sw2", 0, ReasonSessionCreate, "agent-a", "runner-b1", clk.now()); err != nil {
		t.Fatalf("create sw2: %v", err)
	}
	clk.advance(DefaultLeaseTTL + time.Second)
	lapsed, err := l.SweepExpired(ctx, clk.now())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(lapsed) < 2 {
		t.Fatalf("sweep must detect lapsed leases (got %d; sw1/sw2 must be present)", len(lapsed))
	}
	if _, err = l.TryBump(ctx, pfx+"sw1", 1, ReasonLeaseExpiry, "agent-b", "runner-c1", clk.now()); err != nil {
		t.Fatalf("CAS reassign of expired epoch: %v", err)
	}
	remaining := map[string]bool{}
	for _, e := range mustSweep(t, ctx, l, clk.now()) {
		remaining[e.SessionID] = true
	}
	if remaining[pfx+"sw1"] || !remaining[pfx+"sw2"] {
		t.Fatalf("reassigned session must leave the lapsed set; got %+v", remaining)
	}

	// --- concurrency: exactly one accepted writer per epoch (the real race, I1) ---
	const contenders = 32
	var (
		wg      sync.WaitGroup
		winners sync.Map
		success atomic.Int32
	)
	start := make(chan struct{})
	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if e, err := l.TryBump(ctx, pfx+"race", 0, ReasonSessionCreate, "agent-a", "runner-r", clk.now()); err == nil {
				success.Add(1)
				winners.Store(e.Epoch, true)
			}
		}()
	}
	close(start)
	wg.Wait()
	if _, ok := winners.Load(uint64(1)); !ok {
		t.Fatalf("exactly one writer must win epoch 1 under contention (I1)")
	}
	n := 0
	winners.Range(func(_, _ any) bool { n++; return true })
	if n != 1 || success.Load() != 1 {
		t.Fatalf("race produced %d winners, want 1 (I1)", n)
	}
}

func mustSweep(t *testing.T, ctx context.Context, l Ledger, now time.Time) []Epoch {
	t.Helper()
	lapsed, err := l.SweepExpired(ctx, now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return lapsed
}

func TestMemLedgerSemantics(t *testing.T) {
	t.Parallel()
	clk := newStepClock(time.Now())
	testLedgerSemantics(t, context.Background(), NewMemLedger(), clk, fmt.Sprintf("m-%d-", time.Now().UnixNano()))
}
