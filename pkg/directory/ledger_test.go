package directory

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// Invariants under test: I1 (single accepted writer per epoch), I2 (strictly increasing),
// I4 (revive self-fence path), F9 (expired-epoch zombie cannot re-take the session).

func TestTryBumpCASAndStrictlyIncreasing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	l := NewMemLedger()

	// First epoch: required expected is 0 -> epoch 1.
	first, err := l.TryBump(ctx, "s1", 0, ReasonSessionCreate, "agent-a", "runner-a1", now)
	if err != nil {
		t.Fatalf("first bump: %v", err)
	}
	if first.Epoch != 1 {
		t.Fatalf("want epoch 1, got %d", first.Epoch)
	}

	// Stale expected: replaying the create CAS must lose with current exposed.
	_, err = l.TryBump(ctx, "s1", 0, ReasonSessionCreate, "agent-a", "runner-a2", now)
	var stale *StaleEpochError
	if !errors.As(err, &stale) {
		t.Fatalf("want StaleEpochError, got %v", err)
	}
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("errors.Is(ErrStaleEpoch) must hold for CAS loss (I1)")
	}
	if stale.Current != 1 {
		t.Fatalf("stale.Current = %d, want 1", stale.Current)
	}

	// Correct expected: strictly increasing (I2).
	second, err := l.TryBump(ctx, "s1", 1, ReasonClientResume, "agent-b", "runner-b1", now)
	if err != nil {
		t.Fatalf("second bump: %v", err)
	}
	if second.Epoch != 2 {
		t.Fatalf("want epoch 2, got %d", second.Epoch)
	}

	// Replaying epoch-1 CAS must lose even with a plausible owner.
	if _, err = l.TryBump(ctx, "s1", 1, ReasonClientResume, "agent-a", "runner-a1", now); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("replayed old CAS must be stale, got %v", err)
	}
}

func TestConcurrentBumpsExactlyOneWinner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	l := NewMemLedger()

	const contenders = 32
	var (
		wg      sync.WaitGroup
		winners sync.Map // epoch -> bool
	)
	start := make(chan struct{})
	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if e, err := l.TryBump(ctx, "s-race", 0, ReasonSessionCreate, "agent-a", "runner-r", now); err == nil {
				winners.Store(e.Epoch, true)
			}
		}()
	}
	close(start)
	wg.Wait()

	if _, ok := winners.Load(uint64(1)); !ok {
		t.Fatalf("exactly one writer must win epoch 1 (I1)")
	}
	cur, err := l.Current(ctx, "s-race")
	if err != nil || cur.Epoch != 1 {
		t.Fatalf("current epoch = %+v, %v; want exactly 1", cur, err)
	}
}

func TestHeartbeatOwnershipAndExpiryAndRevive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	l := NewMemLedger()

	if _, err := l.TryBump(ctx, "s2", 0, ReasonSessionCreate, "agent-a", "runner-a1", now); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Wrong owner cannot heartbeat (three-layer fence: not-owner sees ErrNotOwner).
	if err := l.Heartbeat(ctx, "s2", "runner-zombie", now); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("wrong owner heartbeat = %v, want ErrNotOwner", err)
	}

	// Lapsed lease: the owner's own heartbeat must STALE (revive drift/monitor - I4 signal).
	later := now.Add(DefaultLeaseTTL + time.Second)
	if err := l.Heartbeat(ctx, "s2", "runner-a1", later); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("owner heartbeat after TTL = %v, want ErrStaleEpoch", err)
	}

	// The stale epoch remains the fencing target: the zombie's epoch lookup still shows 1,
	// so ANY takeover must CAS against it (F9); zombie cannot blind-bump.
	cur, err := l.Current(ctx, "s2")
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if cur.Epoch != 1 {
		t.Fatalf("fencing target must persist after expiry, got %d", cur.Epoch)
	}
}

func TestSweepExpiredDetectionOnlyAndReassignmentCAS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Now()
	l := NewMemLedger()

	if _, err := l.TryBump(ctx, "s3", 0, ReasonSessionCreate, "agent-a", "runner-a1", t0); err != nil {
		t.Fatalf("create s3: %v", err)
	}
	if _, err := l.TryBump(ctx, "s4", 0, ReasonSessionCreate, "agent-a", "runner-b1", t0); err != nil {
		t.Fatalf("create s4: %v", err)
	}

	now := t0.Add(DefaultLeaseTTL + time.Second)
	lapsed, err := l.SweepExpired(ctx, now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(lapsed) != 2 {
		t.Fatalf("sweep must detect both lapsed leases, got %d", len(lapsed))
	}

	// Reassign s3 explicitly (scheduler decision): CAS against expired epoch 1.
	if _, err = l.TryBump(ctx, "s3", 1, ReasonLeaseExpiry, "agent-b", "runner-c1", now); err != nil {
		t.Fatalf("reassign s3: %v", err)
	}

	lapsed, err = l.SweepExpired(ctx, now)
	if err != nil {
		t.Fatalf("sweep after reassign: %v", err)
	}
	if len(lapsed) != 1 || lapsed[0].SessionID != "s4" {
		t.Fatalf("reassigned session must leave the lapsed set, got %+v", lapsed)
	}
}

func TestUnknownSessionErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := NewMemLedger()

	if _, err := l.Current(ctx, "nope"); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("Current on unknown session = %v, want ErrUnknownSession", err)
	}
	if err := l.Heartbeat(ctx, "nope", "runner-x", time.Now()); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("Heartbeat on unknown session = %v, want ErrUnknownSession", err)
	}
}
