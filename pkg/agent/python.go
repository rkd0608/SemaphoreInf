package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
	"github.com/semaphoreinf/platform/pkg/runnerlink"
)

type pythonUnit struct {
	spec          ProcessSpec
	mesh          *runnerlink.ProcessMesh
	outputClaimed bool
	nativeStopped bool
	released      bool
}

// PythonRuntime owns supervised trusted runner processes. It is not a container discovery or
// remote agent implementation. Command and Absent are trusted operator-injected seams.
type PythonRuntime struct {
	Lifetime      context.Context
	Command       func(ProcessSpec) (string, []string, []string)
	Absent        func(context.Context, ProcessSpec, directory.Epoch) error
	RealEngine    bool
	ModelRevision string
	// NativeAbsent must confirm engine/container session removal, not just a closed
	// runner socket. Missing evidence retains the reservation after local child stop.
	NativeAbsent func(context.Context, ProcessSpec) error
	// RestartRelease serves packages that declare process_restart release (plan 10, M2): a
	// finished session is released by restarting its exclusive engine, never by trusting a
	// native acknowledgement the model does not provide.
	RestartRelease *EngineSupervisor
	mu             sync.Mutex
	units          map[string]pythonUnit
}

func (r *PythonRuntime) EnsureReady(ctx context.Context, spec ProcessSpec, e directory.Epoch) error {
	return r.ensure(ctx, spec, e, false)
}

func (r *PythonRuntime) AdoptOnly(ctx context.Context, spec ProcessSpec, e directory.Epoch) error {
	return r.ensure(ctx, spec, e, true)
}

func (r *PythonRuntime) ensure(ctx context.Context, spec ProcessSpec, e directory.Epoch, adopt bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.RealEngine && (r.ModelRevision == "" || spec.ModelRevision != r.ModelRevision) {
		return errors.New("agent: execution model does not match configured real engine")
	}
	if spec.SessionID != e.SessionID || spec.RunnerID != e.OwnerRunner || spec.LeaseEpoch != e.Epoch {
		return directory.ErrNotOwner
	}
	unit, ok := r.units[spec.SessionID]
	if !ok {
		if adopt {
			return errors.New("agent: active Python process missing; no cold restart")
		}
		if r.Command == nil || r.Absent == nil {
			return errors.New("agent: process configuration or absence verifier missing")
		}
		if err := r.Absent(ctx, spec, e); err != nil {
			return err
		}
		name, args, env := r.Command(spec)
		var mesh *runnerlink.ProcessMesh
		var err error
		if r.RealEngine {
			mesh, err = runnerlink.NewEngineProcessMesh(r.Lifetime, name, args, env, r.ModelRevision)
		} else {
			mesh, err = runnerlink.NewProcessMesh(r.Lifetime, name, args, env)
		}
		if err != nil {
			return err
		}
		unit = pythonUnit{spec: spec, mesh: mesh}
		if r.units == nil {
			r.units = map[string]pythonUnit{}
		}
		r.units[spec.SessionID] = unit
	}
	if unit.spec != spec {
		return directory.ErrNotOwner
	}
	if unit.mesh == nil {
		return errors.New("agent: stopped process cannot restart")
	}
	return unit.mesh.ConfirmLease(ctx, e)
}

// Checkpoint is capability-gated by the actual binding under the same execution
// lock as input and rebind. A refusal is never published as a durable checkpoint.
func (r *PythonRuntime) Checkpoint(ctx context.Context, spec ProcessSpec, e directory.Epoch) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.units[spec.SessionID]
	if !r.RealEngine || !ok || u.mesh == nil || u.spec != spec || e.SessionID != spec.SessionID || e.OwnerRunner != spec.RunnerID || e.Epoch != spec.LeaseEpoch {
		return nil, directory.ErrNotOwner
	}
	if err := u.mesh.ConfirmLease(ctx, e); err != nil {
		return nil, err
	}
	return u.mesh.Checkpoint(ctx)
}

func (r *PythonRuntime) Stop(ctx context.Context, spec ProcessSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	unit, ok := r.units[spec.SessionID]
	if !ok {
		return errors.New("agent: Python process absence unknown")
	}
	if !sameResident(unit.spec, spec) || unit.spec.LeaseEpoch > spec.LeaseEpoch {
		return directory.ErrNotOwner
	}
	if unit.mesh != nil {
		if r.RealEngine && !unit.nativeStopped {
			unit.nativeStopped = unit.mesh.StopNative(ctx, spec.SessionID, spec.RunnerID, spec.LeaseEpoch) == nil
		}
		unit.mesh.Close()
		unit.mesh = nil
		r.units[spec.SessionID] = unit
	}
	if r.RealEngine && r.RestartRelease != nil {
		return r.releaseByRestart(ctx, spec, unit)
	}
	if r.RealEngine && !unit.nativeStopped {
		if r.NativeAbsent == nil {
			return directory.ErrExecutionNotStopped
		}
		if err := r.NativeAbsent(ctx, spec); err != nil {
			return err
		}
		unit.nativeStopped = true
		r.units[spec.SessionID] = unit
	}
	return nil
}

// releaseByRestart frees a finished session's capacity by restarting its exclusive engine. The
// caller holds r.mu. A restart is refused while any other session still uses the engine.
func (r *PythonRuntime) releaseByRestart(ctx context.Context, spec ProcessSpec, unit pythonUnit) error {
	if unit.released {
		return nil
	}
	for id, other := range r.units {
		if id != spec.SessionID && other.mesh != nil {
			return errors.New("agent: another live session shares the engine; restart release refused")
		}
	}
	if err := r.RestartRelease.Restart(ctx); err != nil {
		return fmt.Errorf("agent: restart release: %w", err)
	}
	unit.released, unit.nativeStopped = true, true
	r.units[spec.SessionID] = unit
	return nil
}

// Mesh exposes only an already-registered process; gateway routing cannot launch execution.
func (r *PythonRuntime) Mesh(id string) *runnerlink.ProcessMesh {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.units[id].mesh
}

func (r *PythonRuntime) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, unit := range r.units {
		if unit.mesh != nil {
			unit.mesh.Close()
		}
	}
}

func (r *PythonRuntime) PublishLease(ctx context.Context, spec ProcessSpec, e directory.Epoch) error {
	return r.ensure(ctx, spec, e, true)
}

func sameResident(a, b ProcessSpec) bool {
	return a.SessionID == b.SessionID && a.RunnerID == b.RunnerID && a.ModelRevision == b.ModelRevision
}

// Rebind updates a confirmed resident process; it never creates a process or changes its model.
func (r *PythonRuntime) Rebind(ctx context.Context, spec ProcessSpec, e directory.Epoch) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	unit, ok := r.units[spec.SessionID]
	if !ok || unit.mesh == nil || !sameResident(unit.spec, spec) || unit.spec.LeaseEpoch > spec.LeaseEpoch || spec.SessionID != e.SessionID || spec.RunnerID != e.OwnerRunner || spec.LeaseEpoch != e.Epoch {
		return directory.ErrNotOwner
	}
	if err := unit.mesh.ConfirmLease(ctx, e); err != nil {
		return err
	}
	unit.spec = spec
	r.units[spec.SessionID] = unit
	return nil
}

// RelayFrame serializes native input with epoch rebind. A stale command is fenced before
// it reaches Python, rather than being mistaken for an uncertain transport failure.
func (r *PythonRuntime) RelayFrame(ctx context.Context, spec ProcessSpec, frame *sessionpb.Envelope) error {
	return r.relay(ctx, spec, frame, false)
}

func (r *PythonRuntime) ConfirmEmission(ctx context.Context, spec ProcessSpec, frame *sessionpb.Envelope) error {
	return r.relay(ctx, spec, frame, true)
}

func (r *PythonRuntime) relay(ctx context.Context, spec ProcessSpec, frame *sessionpb.Envelope, receipt bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	unit, ok := r.units[spec.SessionID]
	if !ok || unit.mesh == nil || unit.spec != spec || frame == nil || frame.SessionId != spec.SessionID || frame.LeaseEpoch != spec.LeaseEpoch {
		return directory.ErrNotOwner
	}
	if receipt {
		return unit.mesh.ConfirmEmission(ctx, frame)
	}
	return unit.mesh.Send(ctx, frame)
}

// ClaimOutput is one-shot for a resident process: losing a gateway/stream does not prove
// that consumed output was durably replayed. Server recreation cannot silently reset this.
func (r *PythonRuntime) ClaimOutput(spec ProcessSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	unit, ok := r.units[spec.SessionID]
	if !ok || unit.mesh == nil || unit.spec != spec || unit.outputClaimed {
		return directory.ErrNotOwner
	}
	unit.outputClaimed = true
	r.units[spec.SessionID] = unit
	return nil
}
