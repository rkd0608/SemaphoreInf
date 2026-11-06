package agent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// ReviveOutcome enumerates the two legal outcomes of the runner revive protocol
// (plan 02 §11 revive rule; plan 06 §1 doctrine 2, F9):
//
//	revive ⇒ refresh lease ⇒ else fence-self, checkpoint, park
type ReviveOutcome int

const (
	// ReviveExtended means the directory confirmed the lease: emission may resume under
	// the SAME lease_epoch (never a downgraded or re-stamped one — I2).
	ReviveExtended ReviveOutcome = iota
	// ReviveFenced means the lease could not be proven alive (stale/not-owner/unknown/
	// consult-failed): the EmissionGate stays closed, the checkpoint flushes, the runner parks.
	ReviveFenced
)

// String renders the outcome for reason-coded logs (plan 06 §1.5).
func (o ReviveOutcome) String() string {
	if o == ReviveFenced {
		return "fenced"
	}
	return "extended"
}

// fenceReason codes are stale-proof audit identities: any code other than "lease_extended"
// means the runner must stay emission-mute until a NEW epoch is granted (I4).
const (
	ReasonLeaseExtended  = "lease_extended"
	ReasonStaleEpoch     = "stale_epoch"
	ReasonNotOwner       = "not_owner"
	ReasonUnknownSession = "unknown_session"
	ReasonConsultFailed  = "consult_failed"
	ReasonOwnerChanged   = "owner_changed"
)

// ReviveResult is the outcome of one revive consult, reason-coded for the audit trail.
type ReviveResult struct {
	Outcome ReviveOutcome
	Reason  string
	Lease   directory.Epoch // valid only when Outcome == ReviveExtended
}

// EmissionGate is the fenced-output control plane every post-revive emission must pass
// (invariant I4's third enforcement layer, plan 02 §5). It opens ONLY after a successful
// lease refresh and closes permanently on a failed refresh — structurally, no emission can
// precede the refresh or follow the fence (CH-07: zero post-revive emissions from old epoch).
type EmissionGate struct {
	mu        sync.Mutex
	sessionID string
	runnerID  string
	epoch     uint64
	open      bool
	fenced    bool
	reason    string
	clock     Clock
	expires   time.Time
	dropped   uint64 // fenced-emission attempts, counted per the stale-drop-and-count doctrine (I2/F19)
}

// EmissionStamp is the fencing identity each emission must carry downstream (tick-friendly
// projection of the protocol Envelope header, ADR-013 §5: lease_epoch re-validated at ingest).
type EmissionStamp struct {
	SessionID  string
	RunnerID   string
	LeaseEpoch uint64
}

// NewEmissionGate hands back a CLOSED gate: nothing may emit before the first successful
// refresh (no local trust for a freshly revived or starting runner — plan 02 §11).
func NewEmissionGate(sessionID, runnerID string) *EmissionGate {
	return &EmissionGate{sessionID: sessionID, runnerID: runnerID}
}

// Admit returns the stamp a newly-emitted unit must carry, or an error naming the fence
// reason when output is forbidden. Admitting is the ONLY way through the gate.
func (g *EmissionGate) Admit() (EmissionStamp, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.clock != nil && !g.clock.Now().Before(g.expires):
		g.fenced, g.open, g.reason = true, false, "lease_expired"
		g.dropped++
		return EmissionStamp{}, errors.New("emission gated: lease expired")
	case g.fenced:
		g.dropped++
		return EmissionStamp{}, errors.New("emission gated: fenced (" + g.reason + ")")
	case !g.open:
		g.dropped++
		return EmissionStamp{}, errors.New("emission gated: lease not refreshed")
	default:
		return EmissionStamp{SessionID: g.sessionID, RunnerID: g.runnerID, LeaseEpoch: g.epoch}, nil
	}
}

// Open arms the gate for emissions under epoch. Called only with a directory-confirmed
// lease; a DOWNGRADE (epoch lower than previously confirmed) means a stale read raced a
// reassignment — the gate stays closed (I2 defense, F9).
func (g *EmissionGate) Open(epoch uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fenced || epoch < g.epoch {
		return // fenced gates never reopen; epoch downgrade is refused (stale-read defense)
	}
	g.open, g.epoch, g.reason = true, epoch, ReasonLeaseExtended
}

// Fenced closes the gate permanently for emissions, keeping the reason for the audit trail
// (runner-side twin: semaphore_runner.ticks refuses to build ticks when self-fenced, I1).
func (g *EmissionGate) Fenced(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fenced, g.open, g.reason = true, false, reason
}

// Dropped counts refused admission attempts (drop-AND-count, plan 06 §5 billing idempotence).
func (g *EmissionGate) Dropped() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dropped
}

// CheckpointFlusher flushes durable state before a fenced unit parks; the canonical
// definition lives in supervisor.go (revive shares that single seam, plan 02 §11).

// Parker parks a fenced unit: process teardown with the registry record retained (F9
// response: "checkpoint + park"). LocalSupervisor implements this via Park.
type Parker interface {
	Park(ctx context.Context, sessionID, reason string) error
}

// Reviver drives the revive protocol against the directory Ledger client. pkg/agent holds
// a client handle only — session/epoch authority stays in pkg/directory (ADR-001).
type Reviver struct {
	Ledger       directory.Ledger
	Clk          Clock
	Checkpointer CheckpointFlusher // seam: fence ⇒ flush checkpoint (I4), must precede park
	Park         Parker            // seam: fence ⇒ park (F9 response; processor teardown)
}

// SessionRef names the unit whose lease is being refreshed.
type SessionRef struct {
	SessionID string
	RunnerID  string
}

// Revive asks the directory whether this runner still owns its lease. Order is fixed by the
// protocol: refresh FIRST, every other behavior after (plan 06 §1: revive ⇒ refresh lease ⇒
// else fence-self, checkpoint, park). Failure classes:
//
//   - success              → lease confirmed live (same owner) → gate opens under ≥current epoch
//   - ErrStaleEpoch        → lease lapsed (CH-07 TTL pause) → fence
//   - ErrNotOwner          → another runner owns the session → fence
//   - ErrUnknownSession    → session is gone → fence
//   - any consult error    → FAILS CLOSED (fenced): no local trust means no proof, no emission
func (r *Reviver) Revive(ctx context.Context, s SessionRef, gate *EmissionGate) (ReviveResult, error) {
	if err := r.Ledger.Heartbeat(ctx, s.SessionID, s.RunnerID, r.Clk.Now()); err != nil {
		return r.fence(ctx, gate, reasonForHeartbeatErr(err))
	}
	cur, err := r.Ledger.Current(ctx, s.SessionID)
	if err != nil {
		return r.fence(ctx, gate, ReasonConsultFailed)
	}
	if cur.OwnerRunner != s.RunnerID {
		// The heartbeat won but ownership was CAS-taken away before the read: opening the
		// gate on that epoch would resurrect a ghost-writer under the NEW epoch (I1).
		return r.fence(ctx, gate, ReasonOwnerChanged)
	}
	if closed := gate.tryOpen(cur.Epoch, cur.ExpiresAt, r.Clk); !closed {
		return r.fence(ctx, gate, ReasonStaleEpoch) // gate refused downgrade ⇒ stale read raced a bump
	}
	return ReviveResult{Outcome: ReviveExtended, Reason: ReasonLeaseExtended, Lease: cur}, nil
}

// fence closes the gate FIRST (stop emission with zero further admits), flushes the
// checkpoint, then parks the unit — exactly the F9 chain, in that order.
func (r *Reviver) fence(ctx context.Context, gate *EmissionGate, reason string) (ReviveResult, error) {
	gate.Fenced(reason)
	var failures []error
	if r.Checkpointer != nil {
		if err := r.Checkpointer.Flush(ctx, gate.session(), gate.runner()); err != nil {
			failures = append(failures, errors.Join(err, errors.New("fence: checkpoint flush failed")))
		}
	}
	if r.Park != nil {
		if err := r.Park.Park(ctx, gate.session(), "fenced:"+reason); err != nil {
			failures = append(failures, errors.Join(err, errors.New("fence: park failed")))
		}
	}
	if len(failures) > 0 {
		return ReviveResult{Outcome: ReviveFenced, Reason: reason}, errors.Join(failures...)
	}

	return ReviveResult{Outcome: ReviveFenced, Reason: reason}, nil
}

// reasonForHeartbeatErr maps directory sentinel outcomes to fence reason codes.
func reasonForHeartbeatErr(err error) string {
	switch {
	case errors.Is(err, directory.ErrStaleEpoch):
		return ReasonStaleEpoch
	case errors.Is(err, directory.ErrNotOwner):
		return ReasonNotOwner
	case errors.Is(err, directory.ErrUnknownSession):
		return ReasonUnknownSession
	default:
		return ReasonConsultFailed
	}
}

// tryOpen is Open with a downgrade veto so the revive consult can react to a stale read.
func (g *EmissionGate) tryOpen(epoch uint64, expires time.Time, clock Clock) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fenced || epoch < g.epoch {
		return false
	}
	g.open, g.epoch, g.reason = true, epoch, ReasonLeaseExtended
	g.clock, g.expires = clock, expires
	return true
}

// session and runner expose the gate identity to the checkpoint/park seams.
func (g *EmissionGate) session() string { return g.sessionID }
func (g *EmissionGate) runner() string  { return g.runnerID }
