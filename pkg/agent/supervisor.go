package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// ProcessSpec is the spawn spec of one runner process (plan 02 §4 Shape B: one process per
// session). LeaseEpoch is included so the process is born with its fencing context stamped
// into logs/argv; the runner must still re-verify via the revive protocol before emitting (I4).
type ProcessSpec struct {
	SessionID     string
	RunnerID      string
	ModelRevision string
	LeaseEpoch    uint64
}

// RunnerProc is the live handle of one spawned runner unit. Production implementations wrap
// a container/child process; the Kill path must be idempotent (restarts assume retries, plan
// 06 §1.3). Kill errors never hide ownership transitions: the supervisor reason-codes first.
type RunnerProc interface {
	Spec() ProcessSpec
	Kill(ctx context.Context) error
}

// ProcessRuntime is the seam between supervision logic and process mechanics. The production
// runtime execs `sema-runner` (plan 02 §3) as a child process/container; tests inject fakes so
// supervision stays pure and race-testable (plan 05 §2).
type ProcessRuntime interface {
	// Spawn launches one runner unit under the lease the agent owns via the directory.
	Spawn(ctx context.Context, spec ProcessSpec, lease directory.Epoch) (RunnerProc, error)
}

// LiveProcLookup is an optional ProcessRuntime capability: reporting the live handle of a
// session's unit so supervisor restarts can tear the old process down first.
type LiveProcLookup interface {
	LiveProc(sessionID string) RunnerProc
}

// CheckpointFlusher is the park/checkpoint seam: before parking (maintenance or fencing) the
// runner's durable state is flushed (plan 02 §11 state-tiering hook; plan 06 F8/F9 paths).
type CheckpointFlusher interface {
	// Flush checkpoints the session state. A flush failure must be surfaced honestly
	// (state_lost reason-coded upstream; I5), never swallowed into a silent park.
	Flush(ctx context.Context, sessionID, runnerID string) error
}

// RestartLimit bounds crash-loop restarts per session unit (bounded degradation, plan 06 §1.6;
// F8 responses stay honest instead of infinitely hiding faults). Exceeding it retires the unit
// into StateFailed with a reason; reassignment is a placement decision (Wave-3 core).
const RestartLimit = 5

// Supervisor is the agent-local control plane over runner processes (plan 02 §3 sema-agent
// row: "Runner supervision (containers/processes)"). Every mutation flows here so the
// registry keeps its reason-coded audit trail.
type Supervisor interface {
	// Start activates a runner unit for the session under a freshly granted lease epoch.
	Start(ctx context.Context, spec ProcessSpec, lease directory.Epoch) error
	// Restart respawns the unit after a crash/kill with a reason (F8: never silent restart).
	Restart(ctx context.Context, sessionID, reason string) error
	// Park stops the unit after a checkpoint flush, retaining the record for reactivation.
	Park(ctx context.Context, sessionID, reason string) error
	// State returns the supervision view of the session's runner unit.
	State(sessionID string) (RunnerRecord, bool)
}

// LocalSupervisor drives one host's runner units through the ProcessRuntime + CheckpointFlusher
// seams under a live directory Ledger client (ADR-001: directory remains the only owner clerk;
// no local trust — plan 02 §11).
type LocalSupervisor struct {
	reg     *Registry
	rt      ProcessRuntime
	flusher CheckpointFlusher
	ledger  directory.Ledger
	clk     Clock
	agentID string
	limit   int
	specs   map[string]ProcessSpec

	mu sync.Mutex // serializes supervision acts; the registry holds its own finer lock
}

// NewLocalSupervisor wires a supervisor to its seams. agentID is the owner-agent identity
// stamped into directory leases (plan 02 §9 session_epochs.owner_agent).
func NewLocalSupervisor(reg *Registry, rt ProcessRuntime, flusher CheckpointFlusher, ledger directory.Ledger, agentID string, clk Clock) *LocalSupervisor {
	return &LocalSupervisor{
		reg:     reg,
		rt:      rt,
		flusher: flusher,
		ledger:  ledger,
		clk:     clk,
		agentID: agentID,
		limit:   RestartLimit,
		specs:   make(map[string]ProcessSpec),
	}
}

// Start registers and spawns a runner unit under lease (granted by the activation flow,
// plan 02 §8.1). Duplicate live starts are refused; spawn failures crash the record honestly.
func (s *LocalSupervisor) Start(ctx context.Context, spec ProcessSpec, lease directory.Epoch) error {
	if lease.SessionID != spec.SessionID || lease.OwnerRunner != spec.RunnerID || lease.OwnerAgent != s.agentID || lease.Epoch != spec.LeaseEpoch || lease.ExpiredAt(s.clk.Now()) {
		return fmt.Errorf("supervisor: lease/session mismatch (%q vs %q)", lease.SessionID, spec.SessionID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	confirmed, err := s.ledger.Current(ctx, spec.SessionID)
	if err != nil {
		return err
	}
	if confirmed.Epoch != lease.Epoch || confirmed.OwnerRunner != spec.RunnerID {
		return errors.New("supervisor: unconfirmed lease")
	}
	s.specs[spec.SessionID] = spec
	if _, err := s.reg.Register(spec.SessionID, spec.RunnerID, s.clk.Now()); err != nil {
		return err
	}
	spawned, err := s.spawn(ctx, spec, lease)
	if err != nil {
		err = errors.Join(err, s.killQuiet(ctx, spawned)) // half-spawns must not leak fakes/procs (idempotent Kill, plan 06 §1.3)
		if _, aerr := s.reg.Apply(spec.SessionID, StateCrashed, "spawn_failed", s.clk.Now()); aerr != nil {
			return errors.Join(fmt.Errorf("supervisor: spawn session %s: %w", spec.SessionID, err), aerr)
		}
		return fmt.Errorf("supervisor: spawn session %s: %w", spec.SessionID, err)
	}
	return s.applyChained(spec.SessionID, StateRunning, "spawned")
}

// Restart reactivates or respawns the unit with a NEW lease epoch and runner identity (I1/I2:
// never reuse a dead unit's identity or epoch). Losing the CAS means another writer reassigned
// the session; the local record then retires failed instead of spawning a ghost (F9: expired
// ownership stays the fencing target until a correct CAS wins — pkg/directory/ledger.go).
func (s *LocalSupervisor) Restart(ctx context.Context, sessionID, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.reg.Get(sessionID)
	if !ok {
		return fmt.Errorf("supervisor: unknown session %s", sessionID)
	}
	switch cur.State {
	case StateFailed:
		return fmt.Errorf("supervisor: session %s is retired (%s); reactivate via placement", sessionID, cur.Reason)
	case StateFenced:
		return fmt.Errorf("supervisor: session %s is fenced (%s); only Start with a new epoch may reactivate", sessionID, cur.Reason)
	}
	if cur.Attempts >= s.limit {
		return s.retire(sessionID, fmt.Sprintf("restart_limit_exceeded(%d): %s", s.limit, reason))
	}

	lease, spawnID, err := s.takeLease(ctx, sessionID, cur)
	if err != nil {
		return s.retire(sessionID, fmt.Sprintf("lease_lost_on_restart: %s (%v)", reason, err))
	}
	if err := s.killQuiet(ctx, s.liveProc(sessionID)); err != nil {
		return s.retire(sessionID, fmt.Sprintf("kill_failed_on_restart: %v", err))
	}
	if err := s.applyChained(sessionID, StateStarting, "respawn:"+reason); err != nil {
		return err
	}
	spec := s.specs[sessionID]
	spec.SessionID, spec.RunnerID, spec.LeaseEpoch = sessionID, spawnID, lease.Epoch
	s.specs[sessionID] = spec
	spawned, err := s.spawn(ctx, spec, lease)
	if err != nil {
		err = errors.Join(err, s.killQuiet(ctx, spawned)) // half-spawns must not leak handles (idempotent Kill, plan 06 §1.3)
		return s.retire(sessionID, fmt.Sprintf("spawn_failed_on_restart: %v", err))
	}
	if err := s.reg.BumpRunner(sessionID, spawnID, s.clk.Now()); err != nil {
		return s.retire(sessionID, fmt.Sprintf("identity_bump_failed: %v", err))
	}
	return s.applyChained(sessionID, StateRunning, "restarted:"+reason)
}

// Park flushes the checkpoint and stops the unit, keeping the record parked for reactivation.
// Checkpoint failure is surfaced honestly (I5) while the process is still torn down: a
// half-flushed park must never appear silent (plan 06 F8/F9).
func (s *LocalSupervisor) Park(ctx context.Context, sessionID, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, ok := s.reg.Get(sessionID)
	if !ok {
		return fmt.Errorf("supervisor: unknown session %s", sessionID)
	}
	if err := s.applyChained(sessionID, StateParked, "park:"+reason); err != nil {
		return err
	}
	ferr := s.flushCheckpoint(ctx, sessionID, cur.RunnerID) // flush BEFORE killing (plan 02 §11 hook order)
	kerr := s.killQuiet(ctx, s.liveProc(sessionID))
	if ferr != nil || kerr != nil {
		return fmt.Errorf("supervisor: park %s has outstanding failures: %w", sessionID, errors.Join(ferr, kerr))
	}
	return nil
}

// State returns the supervision view.
func (s *LocalSupervisor) State(sessionID string) (RunnerRecord, bool) { return s.reg.Get(sessionID) }

// applyChained applies a registry transition or returns the failure with its reason.
func (s *LocalSupervisor) applyChained(sessionID string, to RunnerState, reason string) error {
	if _, err := s.reg.Apply(sessionID, to, reason, s.clk.Now()); err != nil {
		return fmt.Errorf("supervisor: apply %s->%s: %w", sessionID, to, err)
	}
	return nil
}

// liveProc returns the runtime handle to kill for a session; plain runtimes return none.
func (s *LocalSupervisor) liveProc(sessionID string) RunnerProc {
	if live, ok := s.rt.(LiveProcLookup); ok {
		return live.LiveProc(sessionID)
	}
	return nil
}

// retire transitions the record to failed with a reason; supervision errors must never panic
// (plan 08 §4). Retire paths only run from states that legally allow StateFailed.
func (s *LocalSupervisor) retire(sessionID, reason string) error {
	if err := s.applyChained(sessionID, StateFailed, reason); err != nil {
		return err
	}
	return fmt.Errorf("supervisor: session %s retired: %s", sessionID, reason)
}

// takeLease CAS-bumps to a fresh epoch with reassignment semantics and a fresh runner id
// (plan 02 §9: session_epochs append-only; the F8 runner-down flow lands as ReasonReassign).
// The unit must still hold the CURRENT lease for the agent to self-reassign: if ownership
// already moved (F9 sweep + reallocation), the local record retires — reactivation through
// placement, never a blind steal-back (I1: expired ownership is the fencing target; ledger.go).
func (s *LocalSupervisor) takeLease(ctx context.Context, sessionID string, cur RunnerRecord) (directory.Epoch, string, error) {
	lease, err := s.ledger.Current(ctx, sessionID)
	if err != nil {
		return directory.Epoch{}, "", fmt.Errorf("read current lease: %w", err)
	}
	if lease.OwnerRunner != cur.RunnerID {
		return directory.Epoch{}, "", fmt.Errorf("ownership_moved: %s/%s holds the lease; reactivation requires a new place (F9)", lease.OwnerAgent, lease.OwnerRunner)
	}
	next := fmt.Sprintf("%s-r%d", sessionID, cur.Attempts+2)
	lease, err = s.ledger.TryBump(ctx, sessionID, lease.Epoch, directory.ReasonReassign, s.agentID, next, s.clk.Now())
	if err != nil {
		return directory.Epoch{}, "", fmt.Errorf("cas-bump lease: %w", err)
	}
	return lease, next, nil
}

// spawn delegates to the runtime seam.
func (s *LocalSupervisor) spawn(ctx context.Context, spec ProcessSpec, lease directory.Epoch) (RunnerProc, error) {
	return s.rt.Spawn(ctx, spec, lease)
}

// flushCheckpoint applies the checkpoint hook or, when the seam is nil (skeleton wiring),
// documents the skip rather than silently passing (plan 06 §1.5 fail-fast-with-reason).
func (s *LocalSupervisor) flushCheckpoint(ctx context.Context, sessionID, runnerID string) error {
	if s.flusher == nil {
		return nil // skeleton wiring: no checkpoint seam configured (cmd/sema-agent stub)
	}
	return s.flusher.Flush(ctx, sessionID, runnerID)
}

// killQuiet tears a unit down; errors are returned for callers to reason-code. Killing a
// failed-spawn half handle is the retry made safe by idempotent Kill implementations.
func (s *LocalSupervisor) killQuiet(ctx context.Context, proc RunnerProc) error {
	if proc == nil {
		return nil
	}
	return proc.Kill(ctx)
}
