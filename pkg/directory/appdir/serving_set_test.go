package appdir

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type servingClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *servingClock) get() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *servingClock) add(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }
func newTestServingSet(t *testing.T) (*ServingSet, *servingClock) {
	t.Helper()
	s, err := NewServingSet(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	clock := &servingClock{now: time.Unix(1_000_000, 0)}
	s.now = clock.get
	return s, clock
}

func serves(s *ServingSet, id string, generation int64) error {
	return s.Serving(context.Background(), id, generation)
}

func TestServingSetRules(t *testing.T) {
	t.Run("1 empty at start refuses everything", func(t *testing.T) {
		s, _ := newTestServingSet(t)
		if err := serves(s, "r1", 1); !errors.Is(err, ErrServingSetStale) {
			t.Fatalf("fresh set answered: %v", err)
		}
	})
	t.Run("3 replace serves ready rows at their exact generation only", func(t *testing.T) {
		s, _ := newTestServingSet(t)
		s.Replace(s.Begin(), []Replica{
			{ID: "r1", State: StateReady, Generation: 3},
			{ID: "r2", State: StateDraining, Generation: 1},
			{ID: "r3", State: StateStarting, Generation: 1},
		})
		if err := serves(s, "r1", 3); err != nil {
			t.Fatalf("ready replica refused: %v", err)
		}
		for _, c := range []struct {
			id  string
			gen int64
		}{{"r1", 2}, {"r1", 4}, {"r2", 1}, {"r3", 1}, {"other", 3}} {
			if err := serves(s, c.id, c.gen); !errors.Is(err, ErrNotServingHere) {
				t.Fatalf("%s@%d served: %v", c.id, c.gen, err)
			}
		}
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateDraining, Generation: 3}})
		if err := serves(s, "r1", 3); !errors.Is(err, ErrNotServingHere) {
			t.Fatalf("a directory drain was not applied: %v", err)
		}
	})
	t.Run("2 withdrawn stays out until readmitted, then serves the directory generation", func(t *testing.T) {
		s, _ := newTestServingSet(t)
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateReady, Generation: 1}})
		s.Withdraw("r1")
		if err := serves(s, "r1", 1); !errors.Is(err, ErrNotServingHere) {
			t.Fatalf("withdrawn replica served: %v", err)
		}
		// The directory still says ready (the agent's transition has not committed yet).
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateReady, Generation: 1}})
		if err := serves(s, "r1", 1); !errors.Is(err, ErrNotServingHere) {
			t.Fatalf("a refresh re-added a withdrawn replica: %v", err)
		}
		// Recycle acknowledged: readmit, and the next read carries the bumped generation.
		s.Readmit("r1")
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateReady, Generation: 2}})
		if err := serves(s, "r1", 2); err != nil {
			t.Fatalf("readmitted replica refused at its new generation: %v", err)
		}
		if err := serves(s, "r1", 1); !errors.Is(err, ErrNotServingHere) {
			t.Fatalf("the previous generation still served: %v", err)
		}
	})
	t.Run("withdrawals are forgotten once the replica is gone", func(t *testing.T) {
		s, _ := newTestServingSet(t)
		s.Withdraw("r1")
		s.Replace(s.Begin(), nil)
		s.mu.Lock()
		left := len(s.withdrawn)
		s.mu.Unlock()
		if left != 0 {
			t.Fatalf("withdrawal of a removed replica kept: %d", left)
		}
	})
	t.Run("an older read never overwrites a newer one", func(t *testing.T) {
		s, _ := newTestServingSet(t)
		reconcile := s.Begin() // a reconcile reads while the replica is still recycling …
		refresh := s.Begin()   // … the recycle finishes and refreshes first
		s.Replace(refresh, []Replica{{ID: "r1", State: StateReady, Generation: 2}})
		s.Replace(reconcile, []Replica{{ID: "r1", State: StateRecycling, Generation: 1}})
		if err := serves(s, "r1", 2); err != nil {
			t.Fatalf("a stale reconcile undid the recycle's refresh: %v", err)
		}
	})
	t.Run("4 clear refuses everything", func(t *testing.T) {
		s, _ := newTestServingSet(t)
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateReady, Generation: 1}})
		s.Clear()
		if err := serves(s, "r1", 1); !errors.Is(err, ErrServingSetStale) {
			t.Fatalf("cleared set answered: %v", err)
		}
	})
	t.Run("6 watchdog refuses a set nobody refreshed", func(t *testing.T) {
		s, clock := newTestServingSet(t)
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateReady, Generation: 1}})
		clock.add(900 * time.Millisecond)
		if err := serves(s, "r1", 1); err != nil {
			t.Fatalf("fresh enough set refused: %v", err)
		}
		clock.add(200 * time.Millisecond)
		if err := serves(s, "r1", 1); !errors.Is(err, ErrServingSetStale) {
			t.Fatalf("stale set answered: %v", err)
		}
		s.Replace(s.Begin(), []Replica{{ID: "r1", State: StateReady, Generation: 1}})
		if err := serves(s, "r1", 1); err != nil {
			t.Fatalf("a reconcile did not revive the set: %v", err)
		}
	})
	t.Run("staleness bound must be positive", func(t *testing.T) {
		if _, err := NewServingSet(0); err == nil {
			t.Fatal("zero staleness accepted")
		}
	})
}
