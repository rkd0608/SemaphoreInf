package appdir

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func newLeadershipStore(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	if err := s.Migrate(context.Background(), "../../../infra/migrations/0127_controller_leaders.sql"); err != nil {
		t.Fatal(err)
	}
	return s
}

// One holder leads a scope; another takes over only after the lease has lapsed by the outage
// grace; the same holder (a restarted controller) takes its own lease back at once.
func TestPgLeadershipAcquire(t *testing.T) {
	s := newLeadershipStore(t)
	ctx := t.Context()
	ttl := 200 * time.Millisecond
	s.SetMemberOutageGrace(300 * time.Millisecond)

	if ok, err := s.AcquireLeadership(ctx, "controller:c", "a", ttl); err != nil || !ok {
		t.Fatalf("first holder: %v %v", ok, err)
	}
	if ok, err := s.AcquireLeadership(ctx, "controller:c", "b", ttl); err != nil || ok {
		t.Fatalf("second holder took a live lease: %v %v", ok, err)
	}
	if ok, err := s.AcquireLeadership(ctx, "controller:other", "b", ttl); err != nil || !ok {
		t.Fatalf("another scope is separate: %v %v", ok, err)
	}
	time.Sleep(ttl + 100*time.Millisecond) // lapsed, but within the grace
	if ok, err := s.AcquireLeadership(ctx, "controller:c", "b", ttl); err != nil || ok {
		t.Fatalf("taken within the outage grace: %v %v", ok, err)
	}
	if ok, err := s.AcquireLeadership(ctx, "controller:c", "a", ttl); err != nil || !ok {
		t.Fatalf("holder could not renew its own lapsed lease: %v %v", ok, err)
	}
	time.Sleep(2*ttl + 400*time.Millisecond) // past ttl + the grace beyond expiry
	if ok, err := s.AcquireLeadership(ctx, "controller:c", "b", ttl); err != nil || !ok {
		t.Fatalf("standby did not take over a lapsed lease: %v %v", ok, err)
	}
	if ok, err := s.AcquireLeadership(ctx, "controller:c", "a", ttl); err != nil || ok {
		t.Fatalf("old holder took the lease back: %v %v", ok, err)
	}
	if _, err := s.AcquireLeadership(ctx, "", "a", ttl); err == nil {
		t.Fatal("empty scope accepted")
	}
}

// Hardening E13: two controllers share one member id. The standby waits; when the active one
// dies (stops renewing), the standby leads, joins with a newer epoch that fences the old
// incarnation, and the two never act at the same time.
func TestPgControllerFailoverNeverOverlaps(t *testing.T) {
	s := newLeadershipStore(t)
	ttl := 300 * time.Millisecond
	s.SetMemberOutageGrace(200 * time.Millisecond)

	var mu sync.Mutex
	active := map[string]bool{}
	overlap := false
	epochs := map[string]int64{}
	members := map[string]Member{}
	run := func(holder string) func(context.Context) error {
		return func(ctx context.Context) error {
			m, err := s.Join(ctx, KindController, "controller-run", "cluster", ttl)
			if err != nil {
				return err
			}
			mu.Lock()
			active[holder] = true
			for other, on := range active {
				if other != holder && on {
					overlap = true
				}
			}
			epochs[holder], members[holder] = m.Epoch, m
			mu.Unlock()
			defer func() {
				mu.Lock()
				active[holder] = false
				mu.Unlock()
			}()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(ttl / 3):
					if err := s.Renew(context.WithoutCancel(ctx), m); err != nil {
						return err
					}
				}
			}
		}
	}

	ctxA, killA := context.WithCancel(t.Context())
	doneA := make(chan error, 1)
	go func() { doneA <- HoldLeadership(ctxA, s, "controller:cluster", "a", ttl, nil, run("a")) }()
	waitFor(t, 2*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return active["a"] })

	ctxB, stopB := context.WithCancel(t.Context())
	defer stopB()
	doneB := make(chan error, 1)
	go func() { doneB <- HoldLeadership(ctxB, s, "controller:cluster", "b", ttl, nil, run("b")) }()
	time.Sleep(3 * ttl)
	mu.Lock()
	if active["b"] {
		mu.Unlock()
		t.Fatal("standby acted while the leader was alive")
	}
	mu.Unlock()

	killed := time.Now()
	killA() // the active controller dies: no more renewals
	if err := <-doneA; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader exit: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return active["b"] })
	if took := time.Since(killed); took < ttl {
		t.Fatalf("standby took over after %v, before the lease could lapse", took)
	}
	mu.Lock()
	defer mu.Unlock()
	if overlap {
		t.Fatal("two controllers acted at once")
	}
	if epochs["b"] <= epochs["a"] {
		t.Fatalf("takeover epoch %d not newer than %d", epochs["b"], epochs["a"])
	}
	if err := s.Renew(t.Context(), members["a"]); !errors.Is(err, ErrFenced) {
		t.Fatalf("old incarnation not fenced: %v", err)
	}
}

func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
