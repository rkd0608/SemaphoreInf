package appcontrol

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

type fakeReplica struct {
	recycles atomic.Int32
	fail     bool
	gate     chan struct{}
}

func (r *fakeReplica) Ready() bool      { return true }
func (r *fakeReplica) Endpoint() string { return "http://127.0.0.1:8765/echo" }
func (r *fakeReplica) Recycle(ctx context.Context) error {
	r.recycles.Add(1)
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if r.fail {
		return errors.New("release unconfirmed")
	}
	return nil
}

func (r *fakeReplica) Restart(ctx context.Context) error { return r.Recycle(ctx) }
func specForTest(t *testing.T, capacity int) appspec.Spec {
	t.Helper()
	s, e := appspec.Load("../../apps/examples/echo.json")
	if e != nil {
		t.Fatal(e)
	}
	s.SessionsPerReplica = capacity
	return s
}

func controllerForTest(t *testing.T, r Replica, capacity int, sink UsageSink) *Controller {
	t.Helper()
	c, e := New(Config{Spec: specForTest(t, capacity), Replicas: []Replica{r}, Usage: sink, QueueTimeout: 30 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func noUsage(context.Context, Usage) error { return nil }

func TestConcurrentAdmissionNeverExceedsDeclaredCapacity(t *testing.T) {
	c := controllerForTest(t, &fakeReplica{}, 4, noUsage)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var leases []Lease
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lease, err := c.Acquire(context.Background(), "tenant", "echo")
			if err == nil {
				mu.Lock()
				leases = append(leases, lease)
				mu.Unlock()
			} else if !errors.Is(err, ErrCapacity) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(leases) != 4 || c.Snapshot().Held != 4 || c.Snapshot().Waiting != 0 {
		t.Fatalf("over-admission: %d %+v", len(leases), c.Snapshot())
	}
	for _, l := range leases {
		if e := c.Release(context.Background(), l, "not_connected", false); e != nil {
			t.Fatal(e)
		}
	}
	if c.Snapshot().Held != 0 {
		t.Fatal("admission leaked")
	}
}

func TestSharedReplicaDrainsBeforeRecycleAndHoldsUntilReady(t *testing.T) {
	r := &fakeReplica{gate: make(chan struct{})}
	var recorded atomic.Int32
	c := controllerForTest(t, r, 2, func(context.Context, Usage) error { recorded.Add(1); return nil })
	a, _ := c.Acquire(context.Background(), "tenant-a", "echo")
	b, _ := c.Acquire(context.Background(), "tenant-b", "echo")
	_ = c.Connected(context.Background(), a)
	_ = c.Connected(context.Background(), b)
	if err := c.Release(context.Background(), a, "closed", true); err != nil {
		t.Fatal(err)
	}
	if r.recycles.Load() != 0 || c.Snapshot().Held != 1 {
		t.Fatal("interrupted another live session")
	}
	if _, e := c.Acquire(context.Background(), "tenant", "echo"); !errors.Is(e, ErrCapacity) {
		t.Fatalf("draining replica refilled: %v", e)
	}
	done := make(chan error, 1)
	go func() { done <- c.Release(context.Background(), b, "closed", true) }()
	deadline := time.Now().Add(time.Second)
	for r.recycles.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if _, e := c.Acquire(context.Background(), "tenant", "echo"); !errors.Is(e, ErrCapacity) {
		t.Fatalf("recycling replica admitted: %v", e)
	}
	close(r.gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	next, e := c.Acquire(context.Background(), "tenant-c", "echo")
	if e != nil {
		t.Fatal(e)
	}
	if next.ReplicaID == a.ReplicaID || recorded.Load() != 2 {
		t.Fatal("generation or metering not advanced")
	}
	_ = c.Release(context.Background(), a, "duplicate", true)
	if recorded.Load() != 2 || c.Snapshot().Held != 1 {
		t.Fatal("duplicate release changed usage/capacity")
	}
	_ = c.Release(context.Background(), next, "not_connected", false)
}

func TestReleaseAndMeteringFailuresQuarantineReplica(t *testing.T) {
	for _, meterFailure := range []bool{false, true} {
		t.Run(map[bool]string{true: "usage", false: "recycle"}[meterFailure], func(t *testing.T) {
			r := &fakeReplica{fail: !meterFailure}
			sink := noUsage
			if meterFailure {
				sink = func(context.Context, Usage) error { return errors.New("disk unavailable") }
			}
			c := controllerForTest(t, r, 1, sink)
			l, _ := c.Acquire(context.Background(), "tenant", "echo")
			_ = c.Connected(context.Background(), l)
			if e := c.Release(context.Background(), l, "closed", true); e == nil {
				t.Fatal("failure hidden")
			}
			if c.Snapshot().Failed != 1 {
				t.Fatal("failed replica not quarantined")
			}
			if _, e := c.Acquire(context.Background(), "tenant", "echo"); !errors.Is(e, ErrCapacity) {
				t.Fatalf("capacity released: %v", e)
			}
		})
	}
}

func TestCancelledWaitDoesNotReleaseAnotherSessionAndOperatorCannotInterruptIt(t *testing.T) {
	c := controllerForTest(t, &fakeReplica{}, 1, noUsage)
	l, _ := c.Acquire(context.Background(), "tenant", "echo")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := c.Acquire(ctx, "tenant", "echo"); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if c.Snapshot().Held != 1 || c.Snapshot().Waiting != 0 {
		t.Fatal("cancelled wait changed another reservation")
	}
	if e := c.RecycleIdle(context.Background()); e == nil {
		t.Fatal("operator interrupted session")
	}
	_ = c.Release(context.Background(), l, "not_connected", false)
}

func TestUsageJournalDeduplicatesAndReopens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	log, e := OpenUsageLog(path)
	if e != nil {
		t.Fatal(e)
	}
	if other, e := OpenUsageLog(path); e == nil {
		_ = other.Close()
		t.Fatal("second journal writer accepted")
	}
	start := time.Now()
	row := Usage{SessionID: "id", TenantID: "tenant", App: "echo", ReplicaID: "0:0", StartedAt: start, EndedAt: start.Add(time.Minute), SessionMinutes: 1, Reason: "closed"}
	for range 2 {
		if e := log.Record(context.Background(), row); e != nil {
			t.Fatal(e)
		}
	}
	if totals := log.Totals(); len(totals) != 1 || totals[0].Sessions != 1 || totals[0].SessionMinutes != 1 {
		t.Fatal(totals)
	}
	_ = log.Close()
	log, e = OpenUsageLog(path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = log.Close() }()
	if e := log.Record(context.Background(), row); e != nil {
		t.Fatal(e)
	}
	row.SessionMinutes = 2
	if e := log.Record(context.Background(), row); e == nil {
		t.Fatal("conflicting duplicate accepted")
	}
	damaged := filepath.Join(t.TempDir(), "damaged")
	if e := os.WriteFile(damaged, []byte(`{"session_id":`), 0o600); e != nil {
		t.Fatal(e)
	}
	if other, e := OpenUsageLog(damaged); e == nil {
		_ = other.Close()
		t.Fatal("partial journal accepted")
	}
}
