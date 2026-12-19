package appdir

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

type captureReplica struct {
	ready    atomic.Bool
	captures atomic.Int32
	done     chan struct{}
}

func (r *captureReplica) Ready() bool                   { return r.ready.Load() }
func (r *captureReplica) Endpoint() string              { return "" }
func (r *captureReplica) Recycle(context.Context) error { return nil }
func (r *captureReplica) Restart(context.Context) error { return nil }
func (r *captureReplica) Start(context.Context) error   { return nil }
func (r *captureReplica) Close(context.Context) error   { return nil }
func (r *captureReplica) CaptureStartupCache(context.Context) (bool, error) {
	r.captures.Add(1)
	close(r.done)
	return true, nil
}

func TestStartingReplicaCarriesTheEpochAndReplica(t *testing.T) {
	m := Member{ID: "w1", Kind: KindAgent, Epoch: 3}
	got, replica, ok := StartingReplica(WithStartingReplica(t.Context(), m, "r1"))
	if !ok || got != m || replica != "r1" {
		t.Fatalf("got %+v %q %t", got, replica, ok)
	}
	if _, _, ok := StartingReplica(t.Context()); ok {
		t.Fatal("a plain context named a replica")
	}
}

func TestStartupCaptureRunsOnceAfterTheQuietPeriod(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ready    bool
		replaced bool
		want     int32
	}{{"ready and current", true, false, 1}, {"no longer ready", false, false, 0}, {"slot replaced", true, true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			r := &captureReplica{done: make(chan struct{})}
			r.ready.Store(tc.ready)
			a := &agentRun{cfg: AgentConfig{StartupCaptureDelay: 20 * time.Millisecond, Logger: slog.Default()}, slots: []agentSlot{{replica: r}}}
			if tc.replaced {
				a.slots[0].replica = &captureReplica{done: make(chan struct{})}
			}
			a.scheduleStartupCapture(t.Context(), 0, r)
			select {
			case <-r.done:
			case <-time.After(300 * time.Millisecond):
			}
			if got := r.captures.Load(); got != tc.want {
				t.Fatalf("captures %d, want %d", got, tc.want)
			}
		})
	}
}

func TestStartupCaptureStopsWithTheAgent(t *testing.T) {
	r := &captureReplica{done: make(chan struct{})}
	r.ready.Store(true)
	a := &agentRun{cfg: AgentConfig{StartupCaptureDelay: 50 * time.Millisecond, Logger: slog.Default()}, slots: []agentSlot{{replica: r}}}
	ctx, cancel := context.WithCancel(t.Context())
	a.scheduleStartupCapture(ctx, 0, r)
	cancel()
	time.Sleep(120 * time.Millisecond)
	if r.captures.Load() != 0 {
		t.Fatal("a capture ran after the agent stopped")
	}
}
