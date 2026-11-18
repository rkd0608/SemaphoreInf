package agent

import (
	"context"
	"errors"
	"sync"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// LocalActivationRuntime bridges an agent-owned process registry and explicit readiness/lease
// handshake. Local-only: registry loss requires operator reconciliation, never blind adoption.
// Probe must verify model readiness and convey the confirmed lease; process spawn is not readiness.
type LocalActivationRuntime struct {
	Runtime  ProcessRuntime
	Lookup   LiveProcLookup
	Lifetime context.Context
	Probe    func(context.Context, RunnerProc, directory.Epoch) error
	// Absent must consult a trustworthy execution registry, not merely this process's map.
	// Without positive absence evidence no new process is started after an unknown outcome.
	Absent func(context.Context, ProcessSpec) (bool, error)
	mu     sync.Mutex
}

func (r *LocalActivationRuntime) EnsureReady(ctx context.Context, spec ProcessSpec, lease directory.Epoch) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	proc := r.Lookup.LiveProc(spec.SessionID)
	if proc == nil {
		if r.Absent == nil {
			return errors.New("agent: execution absence verifier missing")
		}
		absent, err := r.Absent(ctx, spec)
		if err != nil {
			return err
		}
		if !absent {
			return errors.New("agent: execution absence not confirmed")
		}
		var spawnErr error
		proc, spawnErr = r.Runtime.Spawn(r.Lifetime, spec, lease)
		if spawnErr != nil {
			return spawnErr
		}
	}
	return r.verify(ctx, proc, spec, lease)
}

func (r *LocalActivationRuntime) AdoptOnly(ctx context.Context, spec ProcessSpec, lease directory.Epoch) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	proc := r.Lookup.LiveProc(spec.SessionID)
	if proc == nil {
		return errors.New("agent: active execution missing; state lost")
	}
	return r.verify(ctx, proc, spec, lease)
}

func (r *LocalActivationRuntime) verify(ctx context.Context, proc RunnerProc, spec ProcessSpec, lease directory.Epoch) error {
	if proc.Spec() != spec {
		return directory.ErrNotOwner
	}
	if r.Probe == nil {
		return errors.New("agent: readiness probe missing")
	}
	return r.Probe(ctx, proc, lease)
}

func (r *LocalActivationRuntime) Stop(ctx context.Context, spec ProcessSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	proc := r.Lookup.LiveProc(spec.SessionID)
	// A missing local record is ambiguous after agent restart; preserve capacity.
	if proc == nil {
		return errors.New("agent: execution absence not confirmed")
	}
	if proc.Spec() != spec {
		return directory.ErrNotOwner
	}
	return proc.Kill(ctx)
}

func (r *LocalActivationRuntime) PublishLease(ctx context.Context, spec ProcessSpec, e directory.Epoch) error {
	return r.AdoptOnly(ctx, spec, e)
}
