package appdir

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func newAgentMetrics(t *testing.T) *AgentMetrics {
	t.Helper()
	m, err := NewAgentMetrics(prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAgentMetricsCountStartsAndRecyclesWithFixedLabels(t *testing.T) {
	m := newAgentMetrics(t)
	m.startFinished(nil, nil, appcontrol.StartupApplication, false)
	m.startFinished(errors.New("pull failed for tenant-7"), nil, appcontrol.StartupPull, false)
	m.startFinished(appcontrol.ErrStartupHealthTimeout, nil, appcontrol.StartupApplication, false)
	m.startFinished(appcontrol.ErrStartupWarmupFailed, nil, appcontrol.StartupWarmup, false)
	m.startFinished(errors.New("x"), nil, appcontrol.StartupPhase("tenant-7 phase"), true)
	m.startFinished(nil, errors.New("directory refused"), appcontrol.StartupApplication, false)
	m.recycleFinished(nil)
	m.recycleFinished(errors.New("baseline not reached"))
	for outcome, want := range map[string]float64{"ready": 1, "failed": 4, "transition_failed": 1} {
		if got := testutil.ToFloat64(m.starts.WithLabelValues(outcome)); got != want {
			t.Fatalf("starts %s = %v, want %v", outcome, got, want)
		}
	}
	for _, c := range []struct{ phase, reason string }{
		{"image_pull", "phase_failed"}, {"application_startup", "startup_timeout"}, {"other", "checkpoint_failed"}, {"application_warmup", "phase_failed"},
	} {
		if got := testutil.ToFloat64(m.startFailures.WithLabelValues(c.phase, c.reason)); got != 1 {
			t.Fatalf("failure %s/%s = %v", c.phase, c.reason, got)
		}
	}
	if testutil.ToFloat64(m.recycles.WithLabelValues("ready")) != 1 || testutil.ToFloat64(m.recycles.WithLabelValues("failed")) != 1 {
		t.Fatal("recycle outcomes not counted")
	}
	var nilMetrics *AgentMetrics
	nilMetrics.startFinished(nil, nil, appcontrol.StartupSpec, false)
	nilMetrics.recycleFinished(nil)
	nilMetrics.renewFailed()
	nilMetrics.leaseLost()
}

// renewOnly answers Renew from a script; nothing else is called by keepLease.
type renewOnly struct {
	AgentDirectory
	mu   sync.Mutex
	errs []error
}

func (d *renewOnly) Renew(context.Context, Member) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.errs) == 0 {
		return nil
	}
	err := d.errs[0]
	d.errs = d.errs[1:]
	return err
}

func TestKeepLeaseCountsRenewFailuresAndFencing(t *testing.T) {
	m := newAgentMetrics(t)
	dir := &renewOnly{errs: []error{errors.New("directory unavailable"), ErrFenced}}
	ctx, fence := context.WithCancelCause(context.Background())
	defer fence(nil)
	done := make(chan struct{})
	go func() {
		keepLease(ctx, dir, Member{ID: "agent", Epoch: 3, TTL: 300 * time.Millisecond}, 0, fence, slog.New(slog.DiscardHandler), m)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("keepLease did not fence")
	}
	if !errors.Is(context.Cause(ctx), ErrFenced) {
		t.Fatalf("cause %v", context.Cause(ctx))
	}
	if got := testutil.ToFloat64(m.renewFailures); got != 1 {
		t.Fatalf("renew failures = %v", got)
	}
	if got := testutil.ToFloat64(m.leaseLosses); got != 1 {
		t.Fatalf("lease losses = %v", got)
	}
}

// With an outage grace, a worker keeps serving through failed renewals well past its lease,
// and still fences at once when the directory says it is fenced.
func TestKeepLeaseRidesAnOutageWithinTheGrace(t *testing.T) {
	m := newAgentMetrics(t)
	down := errors.New("directory unavailable")
	dir := &renewOnly{errs: []error{down, down, down, down, down, down, down, down, nil, ErrFenced}}
	ctx, fence := context.WithCancelCause(context.Background())
	defer fence(nil)
	done := make(chan struct{})
	go func() {
		// 100 ms ticks: eight failures are 800 ms, past the 300 ms lease, inside the grace.
		keepLease(ctx, dir, Member{ID: "agent", Epoch: 3, TTL: 300 * time.Millisecond}, 5*time.Second, fence, slog.New(slog.DiscardHandler), m)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("keepLease did not fence")
	}
	if got := testutil.ToFloat64(m.renewFailures); got != 8 {
		t.Fatalf("renew failures = %v, want 8 ridden out before the fence", got)
	}
}
