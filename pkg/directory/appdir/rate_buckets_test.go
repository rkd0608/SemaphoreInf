package appdir

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newRateBucketStore(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	if err := s.Migrate(context.Background(), "../../../infra/migrations/0126_rate_buckets.sql"); err != nil {
		t.Fatal(err)
	}
	return s
}

// A bucket grants its burst, then refuses with a retry hint, and is shared by every caller
// (gateways) because it lives in Postgres.
func TestPgRateBucketBurstThenRefuse(t *testing.T) {
	s := newRateBucketStore(t)
	ctx := t.Context()
	for i := range 3 {
		ok, _, err := s.TakeRateToken(ctx, "org:a", 6, 3)
		if err != nil || !ok {
			t.Fatalf("take %d: %v %v", i, ok, err)
		}
	}
	ok, retry, err := s.TakeRateToken(ctx, "org:a", 6, 3)
	if err != nil || ok {
		t.Fatalf("fourth take granted: %v %v", ok, err)
	}
	if retry <= 0 || retry > 10*time.Second {
		t.Fatalf("retry %v", retry)
	}
	// Another bucket is separate.
	if ok, _, err := s.TakeRateToken(ctx, "org:b", 6, 3); err != nil || !ok {
		t.Fatalf("other bucket: %v %v", ok, err)
	}
}

// Concurrent takes never grant more than the burst.
func TestPgRateBucketConcurrentTakesHonourBurst(t *testing.T) {
	s := newRateBucketStore(t)
	ctx := t.Context()
	var granted atomic.Int64
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _, err := s.TakeRateToken(ctx, "key:x", 1, 5); err == nil && ok {
				granted.Add(1)
			} else if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if granted.Load() != 5 {
		t.Fatalf("granted %d, want 5", granted.Load())
	}
}

// Tokens refill at the per-minute rate.
func TestPgRateBucketRefills(t *testing.T) {
	s := newRateBucketStore(t)
	ctx := t.Context()
	if ok, _, err := s.TakeRateToken(ctx, "org:r", 600, 1); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _, _ := s.TakeRateToken(ctx, "org:r", 600, 1); ok {
		t.Fatal("granted past the burst")
	}
	time.Sleep(150 * time.Millisecond) // 10 per second
	if ok, _, err := s.TakeRateToken(ctx, "org:r", 600, 1); err != nil || !ok {
		t.Fatalf("not refilled: %v %v", ok, err)
	}
	if n, err := s.PruneRateBuckets(ctx, time.Hour); err != nil || n != 0 {
		t.Fatalf("pruned a fresh bucket: %d %v", n, err)
	}
	if n, err := s.PruneRateBuckets(ctx, 0); err != nil || n != 1 {
		t.Fatalf("prune idle: %d %v", n, err)
	}
}

func TestRateTokenRejectsBadLimits(t *testing.T) {
	s := &Store{}
	for _, c := range []struct{ per, burst int }{{0, 1}, {1, 0}, {-1, 1}} {
		if _, _, err := s.TakeRateToken(context.Background(), "b", c.per, c.burst); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
	if _, _, err := s.TakeRateToken(context.Background(), "", 1, 1); err == nil {
		t.Fatal("accepted an empty bucket")
	}
}
