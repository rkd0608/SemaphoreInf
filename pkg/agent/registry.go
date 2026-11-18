package agent

import (
	"fmt"
	"sync"
	"time"
)

// RunnerState is a supervision lifecycle state for one runner process
// (plan 02 §11 agent row; plan 06 F8: never a silent restart — every change is reason-coded).
type RunnerState string

const (
	// StateStarting marks a registered-but-not-yet-spawned runner unit.
	StateStarting RunnerState = "starting"
	// StateRunning marks a spawned, assumed-healthy runner unit (health still goes through the watchdog).
	StateRunning RunnerState = "running"
	// StateParked marks a check-pointed and stopped unit that retains its registry record for reactivation.
	StateParked RunnerState = "parked"
	// StateFenced marks a unit that lost its lease proof (I4) and is check-pointed + parked, terminal.
	StateFenced RunnerState = "fenced"
	// StateCrashed marks a unit whose process exited or failed to spawn; restart may follow.
	StateCrashed RunnerState = "crashed"
	// StateFailed marks a permanently retired unit (restart limit exceeded or honest state-lost path).
	StateFailed RunnerState = "failed"
)

// runnerTransitions is the closed supervision transition table. Anything else is a logic
// error and is rejected loudly (plan 06 §1.5 fail-fast-with-reason).
var runnerTransitions = map[RunnerState]map[RunnerState]bool{
	StateStarting: {StateRunning: true, StateCrashed: true, StateFailed: true, StateFenced: true, StateParked: true},
	StateRunning:  {StateParked: true, StateFenced: true, StateCrashed: true, StateFailed: true, StateStarting: true},
	StateParked:   {StateStarting: true, StateFailed: true},
	StateFenced:   {StateStarting: true}, // re-activation always carries a NEW lease epoch (I2)
	StateCrashed:  {StateStarting: true, StateFailed: true},
	StateFailed:   {},
}

// canTransition reports whether from→to is legal under the supervision table.
func canTransition(from, to RunnerState) bool { return runnerTransitions[from][to] }

// RunnerRecord is one supervised runner unit, keyed by session (Shape B: one process per
// session, plan 02 §4). RunnerID changes on every respawn so lease identity is never reused.
type RunnerRecord struct {
	SessionID string
	RunnerID  string
	State     RunnerState
	Attempts  int // spawns so far, including restarts
	Reason    string
	Since     time.Time // last transition time (injected clock domain)
}

// RunnerEvent is a reason-coded supervision transition, appended to the registry audit trail
// (plan 06 §1.5: every transition emits a reason; second copy of the directory event doctrine).
type RunnerEvent struct {
	At       time.Time
	Session  string
	From, To RunnerState
	Reason   string
}

// Registry is the agent-local runner registry with states and an audit trail. It is the
// single point of truth for what the AGENT believes locally — never mistaken for ownership
// authority, which is the directory Ledger (ADR-001; plan 02 §11 "no local trust").
type Registry struct {
	mu        sync.Mutex
	runners   map[string]*RunnerRecord // keyed by session_id
	events    []RunnerEvent
	maxEvents int // bounded audit trail; overflow drops the oldest (explicit policy)
}

// MaxRegistryEvents bounds the audit trail (bounded degradation, plan 06 §1.6).
const MaxRegistryEvents = 4096

// NewRegistry returns an empty runner registry.
func NewRegistry() *Registry {
	return &Registry{
		runners:   make(map[string]*RunnerRecord),
		maxEvents: MaxRegistryEvents,
	}
}

// Register records a new starting unit for sessionID. It rejects duplicate live sessions
// (one runner per session — Shape B invariant, plan 02 §4).
func (r *Registry) Register(sessionID, runnerID string, now time.Time) (*RunnerRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.runners[sessionID]; ok {
		return nil, fmt.Errorf("registry: session %s already supervised as %s/%s", sessionID, rec.RunnerID, rec.State)
	}
	rec := &RunnerRecord{SessionID: sessionID, RunnerID: runnerID, State: StateStarting, Reason: "register", Since: now}
	r.runners[sessionID] = rec
	r.appendLocked(RunnerEvent{At: now, Session: sessionID, From: "", To: StateStarting, Reason: "register"})
	copy := *rec
	return &copy, nil
}

// Apply moves the runner for sessionID from its current state to to with a reason code.
// Same-state applies are idempotent no-ops (plan 06 §1.3: correctness never depends on
// their rarity); illegal transition paths are rejected loudly so logic bug classes surface
// here, not in prod (plan 06 §1.5 fail-fast-with-reason).
func (r *Registry) Apply(sessionID string, to RunnerState, reason string, now time.Time) (RunnerRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.runners[sessionID]
	if !ok {
		return RunnerRecord{}, fmt.Errorf("registry: unknown session %s", sessionID)
	}
	if rec.State != to && !canTransition(rec.State, to) {
		return RunnerRecord{}, fmt.Errorf("registry: illegal transition %s->%s for session %s", rec.State, to, sessionID)
	}
	if rec.State == to {
		rec.Reason, rec.Since = reason, now
		return *rec, nil
	}
	from := rec.State
	rec.State, rec.Reason, rec.Since = to, reason, now
	if to == StateStarting {
		rec.Attempts++
	}
	r.appendLocked(RunnerEvent{At: now, Session: sessionID, From: from, To: to, Reason: reason})
	return *rec, nil
}

// Get returns a defensive copy of the record for sessionID.
func (r *Registry) Get(sessionID string) (RunnerRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.runners[sessionID]
	if !ok {
		return RunnerRecord{}, false
	}
	return *rec, true
}

// BumpRunner swaps the runner identity for a restarted unit (new lease ⇒ new runner id,
// never a reused identity: I1 fencing depends on runner identity distinctness).
func (r *Registry) BumpRunner(sessionID, newRunnerID string, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.runners[sessionID]
	if !ok {
		return fmt.Errorf("registry: unknown session %s", sessionID)
	}
	rec.RunnerID = newRunnerID
	return nil
}

// Events returns a copy of the registered transitions (bounded; oldest first).
func (r *Registry) Events() []RunnerEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RunnerEvent, len(r.events))
	copy(out, r.events)
	return out
}

// appendLocked adds an event under the lock, dropping oldest beyond the bound.
func (r *Registry) appendLocked(ev RunnerEvent) {
	if len(r.events) >= r.maxEvents {
		keep := r.events[len(r.events)-r.maxEvents+1:]
		r.events = append(make([]RunnerEvent, 0, r.maxEvents), keep...)
	}
	r.events = append(r.events, ev)
}
