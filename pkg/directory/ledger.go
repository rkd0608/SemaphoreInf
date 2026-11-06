package directory

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Lease parameters (initial values per plan 02 §9; tune at Wave-2 integration).
const (
	DefaultLeaseTTL       = 30 * time.Second
	DefaultHeartbeatEvery = 10 * time.Second
)

// Ledger is the durable authority boundary for ownership (ADR-001: ONLY pkg/directory touches
// session/epoch state). Production implementation = Postgres CAS adapter; this interface is
// small by design so in-memory and SQL implementations must satisfy identical invariants.
type Ledger interface {
	// TryBump performs the ownership CAS: inserts lease_epoch = expected+1 (epoch numbering
	// starts at 1; the required expected for a fresh session is 0). Stale expected epochs
	// return StaleEpochError — two concurrent bumps can never both win (I1).
	TryBump(ctx context.Context, sessionID string, expectedEpoch uint64, reason EpochReason, ownerAgent, ownerRunner string, now time.Time) (Epoch, error)

	// Heartbeat extends the caller's own lease. Wrong-owner servants get ErrNotOwner; lapsed
	// leases get StaleEpochError — a revived runner must fence-self on this outcome (I4).
	Heartbeat(ctx context.Context, sessionID, ownerRunner string, now time.Time) error

	// Current returns the live ownership generation, or ErrUnknownSession.
	Current(ctx context.Context, sessionID string) (Epoch, error)

	// SweepExpired reports lapsed ownership generations. Reassignment is a SCHEDULER decision
	// expressed by TryBump(expected=expired.Epoch) with the correct reason — the ledger stays
	// safe-if-never-swept: an expired epoch stays the fencing target until someone correctly
	// bumps it (F9 zombies cannot, their expected epoch mismatches after reallocation).
	SweepExpired(ctx context.Context, now time.Time) ([]Epoch, error)
}

// MemLedger implements Ledger with real CAS semantics in memory. It backs invariant tests and
// simulated-fleet runs. Precondition documented per method; Postgres adapter mirrors semantics.
type MemLedger struct {
	mu     sync.Mutex
	epochs map[string]Epoch
}

// NewMemLedger returns an empty in-memory ledger.
func NewMemLedger() *MemLedger {
	return &MemLedger{epochs: make(map[string]Epoch)}
}

// TryBump implements the CAS insert with UNIQUE(session_id, lease_epoch) semantics.
func (m *MemLedger) TryBump(_ context.Context, sessionID string, expectedEpoch uint64, reason EpochReason, ownerAgent, ownerRunner string, now time.Time) (Epoch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, ok := m.epochs[sessionID]
	if !ok {
		if expectedEpoch != 0 {
			return Epoch{}, &StaleEpochError{SessionID: sessionID, Expected: expectedEpoch, Current: 0}
		}
	} else if cur.Epoch != expectedEpoch {
		return Epoch{}, &StaleEpochError{SessionID: sessionID, Expected: expectedEpoch, Current: cur.Epoch}
	}

	next := Epoch{
		SessionID:   sessionID,
		Epoch:       cur.Epoch + 1, // zero when absent: first epoch is 1
		OwnerAgent:  ownerAgent,
		OwnerRunner: ownerRunner,
		Reason:      reason,
		LeasedAt:    now,
		ExpiresAt:   now.Add(DefaultLeaseTTL),
	}
	m.epochs[sessionID] = next
	return next, nil
}

// Heartbeat extends the caller's lease when the caller is the owner and the lease is alive.
func (m *MemLedger) Heartbeat(_ context.Context, sessionID, ownerRunner string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, ok := m.epochs[sessionID]
	if !ok {
		return ErrUnknownSession
	}
	if cur.OwnerRunner != ownerRunner {
		return ErrNotOwner
	}
	if !now.Before(cur.ExpiresAt) {
		return &StaleEpochError{SessionID: sessionID, Expected: cur.Epoch, Current: cur.Epoch}
	}

	cur.ExpiresAt = now.Add(DefaultLeaseTTL)
	m.epochs[sessionID] = cur
	return nil
}

// Current returns the live ownership generation or ErrUnknownSession.
func (m *MemLedger) Current(_ context.Context, sessionID string) (Epoch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, ok := m.epochs[sessionID]
	if !ok {
		return Epoch{}, ErrUnknownSession
	}
	return cur, nil
}

// SweepExpired returns lapsed ownership generations without mutating them (detection only;
// reassignment is an explicit TryBump so the fencing target stays stable for zombies — F9).
func (m *MemLedger) SweepExpired(_ context.Context, now time.Time) ([]Epoch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var expired []Epoch
	for _, cur := range m.epochs {
		if !now.Before(cur.ExpiresAt) {
			expired = append(expired, cur)
		}
	}
	return expired, nil
}

// String renders a compact ownership identity for logs.
func (e Epoch) String() string {
	return fmt.Sprintf("session=%s lease_epoch=%d owner=%s/%s reason=%s", e.SessionID, e.Epoch, e.OwnerAgent, e.OwnerRunner, e.Reason)
}
