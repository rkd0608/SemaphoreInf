package appdir

import (
	"context"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Startup cache capture timing on the agent loop (ADR-153 agent item 1). A replica that
// started with a cache miss archives its cache once it is ready and has stayed ready through
// a quiet period, which covers the gateway's first probes; captures never run while a start
// is still compiling or warming.

const (
	defaultStartupCaptureDelay = 60 * time.Second
	startupCaptureTimeout      = 30 * time.Minute
)

type startingReplicaKey struct{}

type startingReplica struct {
	member  Member
	replica string
}

// WithStartingReplica tells the replica factory which directory replica and agent epoch it
// builds for, so per-replica services (the startup cache transport) can be bound to them.
func WithStartingReplica(ctx context.Context, m Member, replica string) context.Context {
	return context.WithValue(ctx, startingReplicaKey{}, startingReplica{member: m, replica: replica})
}

// StartingReplica returns the agent epoch and directory replica ID a NewExactReplica or
// NewReplica call builds for.
func StartingReplica(ctx context.Context) (Member, string, bool) {
	v, ok := ctx.Value(startingReplicaKey{}).(startingReplica)
	return v.member, v.replica, ok && v.replica != ""
}

type startupCapturer interface {
	CaptureStartupCache(context.Context) (bool, error)
}

// scheduleStartupCapture captures a ready replica's startup cache after the quiet period if
// the slot still holds the same ready replica then. It ends with the agent loop.
func (a *agentRun) scheduleStartupCapture(ctx context.Context, slot int, replica appcontrol.ManagedReplica) {
	capturer, ok := replica.(startupCapturer)
	if !ok {
		return
	}
	delay := a.cfg.StartupCaptureDelay
	if delay <= 0 {
		delay = defaultStartupCaptureDelay
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		a.mu.Lock()
		current := a.slots[slot].replica == replica
		a.mu.Unlock()
		if !current || !replica.Ready() {
			return
		}
		call, cancel := context.WithTimeout(ctx, startupCaptureTimeout)
		defer cancel()
		if captured, err := capturer.CaptureStartupCache(call); err != nil {
			a.cfg.Logger.Warn("startup cache capture failed", "slot", slot, "error", err)
		} else if captured {
			a.cfg.Logger.Info("startup cache captured", "slot", slot)
		}
	}()
}
