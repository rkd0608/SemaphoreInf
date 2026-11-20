package appcontrol

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

type poolReplica struct {
	ready                    atomic.Bool
	starts, closes, restarts atomic.Int32
	gate                     <-chan struct{}
	failStart, failClose     bool
	endpoint                 string
}

func (r *poolReplica) Start(ctx context.Context) error {
	r.starts.Add(1)
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if r.failStart {
		return errors.New("start failed")
	}
	r.ready.Store(true)
	return nil
}
func (r *poolReplica) Ready() bool                       { return r.ready.Load() }
func (r *poolReplica) Endpoint() string                  { return r.endpoint }
func (r *poolReplica) Recycle(context.Context) error     { r.restarts.Add(1); return nil }
func (r *poolReplica) Restart(ctx context.Context) error { return r.Recycle(ctx) }
func (r *poolReplica) Close(context.Context) error {
	r.closes.Add(1)
	if r.failClose {
		return errors.New("cleanup unconfirmed")
	}
	r.ready.Store(false)
	return nil
}

func testPool(t *testing.T, minWarm, max int, factory ReplicaFactory) *Controller {
	t.Helper()
	spec := specForTest(t, 1)
	spec.Scaling.MinWarm = minWarm
	spec.Scaling.MaxReplicas = max
	c, err := New(Config{Spec: spec, Factory: factory, Usage: noUsage, QueueTimeout: time.Second, IdleTimeout: 40 * time.Millisecond, ReconcileInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return c
}

func awaitPool(t *testing.T, c *Controller, predicate func(Snapshot) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if predicate(c.Snapshot()) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("pool state did not converge: %+v", c.Snapshot())
}

func TestWarmPoolDoesNotAdmitStartingReplica(t *testing.T) {
	gate := make(chan struct{})
	r := &poolReplica{gate: gate, endpoint: "http://warm/echo"}
	c := testPool(t, 1, 1, func(context.Context, int) (ManagedReplica, error) { return r, nil })
	started := make(chan error, 1)
	go func() { started <- c.Start(context.Background()) }()
	awaitPool(t, c, func(s Snapshot) bool { return s.Starting == 1 })
	acquired := make(chan Lease, 1)
	go func() { l, _ := c.Acquire(context.Background(), "tenant", "echo"); acquired <- l }()
	awaitPool(t, c, func(s Snapshot) bool { return s.Waiting == 1 })
	select {
	case <-acquired:
		t.Fatal("starting replica admitted")
	default:
	}
	close(gate)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	lease := <-acquired
	if lease.Endpoint != r.endpoint {
		t.Fatal("wrong pinned endpoint")
	}
	_ = c.Release(context.Background(), lease, "not_connected", false)
}

func TestPoolScalesForQueuedDemandAndReapsOnlyIdleSurplus(t *testing.T) {
	var created atomic.Int32
	c := testPool(t, 1, 2, func(_ context.Context, index int) (ManagedReplica, error) {
		created.Add(1)
		return &poolReplica{endpoint: fmt.Sprintf("http://replica-%d/echo", index)}, nil
	})
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	a, err := c.Acquire(context.Background(), "tenant-a", "echo")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Acquire(context.Background(), "tenant-b", "echo")
	if err != nil {
		t.Fatal(err)
	}
	if a.ReplicaID == b.ReplicaID || a.Endpoint == b.Endpoint || created.Load() != 2 {
		t.Fatal("demand did not get distinct pinned replicas")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := c.Acquire(ctx, "tenant-c", "echo"); !errors.Is(err, ErrCapacity) {
		t.Fatal("max replicas exceeded")
	}
	_ = c.Release(context.Background(), b, "not_connected", false)
	awaitPool(t, c, func(s Snapshot) bool { return s.Owned == 1 && s.Held == 1 })
	c.mu.Lock()
	stillPinned := c.sessions[a.SessionID].lease
	c.mu.Unlock()
	if stillPinned != a {
		t.Fatal("scale-down moved the live session")
	}
	next, err := c.Acquire(context.Background(), "tenant-c", "echo")
	if err != nil {
		t.Fatal(err)
	}
	if next.ReplicaID == b.ReplicaID {
		t.Fatal("allocation identity reused across scale-down")
	}
	_ = c.Release(context.Background(), next, "not_connected", false)
	_ = c.Release(context.Background(), a, "not_connected", false)
	awaitPool(t, c, func(s Snapshot) bool { return s.Owned == 1 && s.Held == 0 })
}

func TestZeroWarmPoolColdStartsAndReturnsToZero(t *testing.T) {
	var created atomic.Int32
	c := testPool(t, 0, 1, func(context.Context, int) (ManagedReplica, error) {
		created.Add(1)
		return &poolReplica{endpoint: "http://cold/echo"}, nil
	})
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if created.Load() != 0 {
		t.Fatal("zero-warm pool eagerly allocated")
	}
	lease, err := c.Acquire(context.Background(), "tenant", "echo")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Release(context.Background(), lease, "not_connected", false)
	awaitPool(t, c, func(s Snapshot) bool { return s.Owned == 0 })
	if created.Load() != 1 {
		t.Fatal("cold start retried unexpectedly")
	}
}

func TestFailedWarmStartRetainsOwnerWithoutBlindRetry(t *testing.T) {
	r := &poolReplica{endpoint: "http://failed", failStart: true}
	var created atomic.Int32
	c := testPool(t, 1, 2, func(context.Context, int) (ManagedReplica, error) { created.Add(1); return r, nil })
	if err := c.Start(context.Background()); err == nil {
		t.Fatal("failed warm start succeeded")
	}
	if c.Ready() || c.Snapshot().Failed != 1 || c.Snapshot().Owned != 1 {
		t.Fatal("failed allocation lost")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, _ = c.Acquire(ctx, "tenant", "echo")
	if created.Load() != 1 {
		t.Fatal("failed start caused automatic retries")
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.closes.Load() != 1 {
		t.Fatal("failed owner not reaped")
	}
}

func TestFailedScaleDownRetainsAllocation(t *testing.T) {
	r := &poolReplica{endpoint: "http://retained", failClose: true}
	c := testPool(t, 0, 1, func(context.Context, int) (ManagedReplica, error) { return r, nil })
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	lease, err := c.Acquire(context.Background(), "tenant", "echo")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Release(context.Background(), lease, "not_connected", false)
	awaitPool(t, c, func(s Snapshot) bool { return s.Failed == 1 })
	if c.Snapshot().Owned != 1 || r.closes.Load() != 1 {
		t.Fatal("uncertain removal retried or dropped")
	}
	if err := c.Close(context.Background()); err == nil {
		t.Fatal("uncertain cleanup hidden")
	}
	// Explicit reconciliation makes the test owner cleanable; no automatic retry did so.
	r.failClose = false
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPoolCloseRefusesLiveSessionsAndJoinsStartingWorker(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		c := testPool(t, 0, 1, func(context.Context, int) (ManagedReplica, error) { return &poolReplica{endpoint: "http://live"}, nil })
		_ = c.Start(context.Background())
		l, err := c.Acquire(context.Background(), "tenant", "echo")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Close(context.Background()); err == nil {
			t.Fatal("terminated a live session")
		}
		_ = c.Release(context.Background(), l, "closed", false)
	})
	t.Run("starting", func(t *testing.T) {
		gate := make(chan struct{})
		r := &poolReplica{gate: gate}
		c := testPool(t, 0, 1, func(context.Context, int) (ManagedReplica, error) { return r, nil })
		_ = c.Start(context.Background())
		done := make(chan struct{})
		go func() { _, _ = c.Acquire(context.Background(), "tenant", "echo"); close(done) }()
		awaitPool(t, c, func(s Snapshot) bool { return s.Starting == 1 })
		if err := c.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		<-done
		if r.closes.Load() != 1 {
			t.Fatal("cancelled start owner leaked")
		}
	})
}

func TestPoolShutdownCleansRuntimeAndReportsUnsettledUsage(t *testing.T) {
	spec := specForTest(t, 1)
	spec.Scaling.MinWarm = 0
	spec.Scaling.MaxReplicas = 1
	r := &poolReplica{endpoint: "http://usage-failure"}
	c, err := New(Config{Spec: spec, Factory: func(context.Context, int) (ManagedReplica, error) { return r, nil }, Usage: func(context.Context, Usage) error { return errors.New("usage disk failed") }})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	lease, err := c.Acquire(context.Background(), "tenant", "echo")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Connected(context.Background(), lease)
	if err := c.Release(context.Background(), lease, "closed", true); err == nil {
		t.Fatal("usage failure hidden")
	}
	if err := c.Close(context.Background()); err == nil {
		t.Fatal("shutdown hid unsettled usage")
	}
	if r.closes.Load() != 1 || c.Snapshot().Owned != 0 {
		t.Fatal("failed usage prevented physical cleanup")
	}
}
