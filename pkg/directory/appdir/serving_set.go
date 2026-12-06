package appdir

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ServingSet is the worker ingress's local answer to "is this replica generation serving here?"
// (ADR-117). It replaces a control-plane call on every gateway request. The agent maintains it
// from its own transitions and its reconcile loop; it is a cache of facts the agent establishes,
// never a source of truth, and every rule fails closed:
//
//  1. Empty at start: nothing is serving until the directory has acknowledged it ready.
//  2. Withdraw before leaving ready: the agent removes a replica before it starts any recycle,
//     failure, retirement or close, and a refresh never re-adds a withdrawn replica until the
//     agent readmits it after the directory acknowledged it ready again.
//  3. Replace on every reconcile, from the directory rows the loop already reads (generations
//     included), so directory-initiated drains, suspends and retirements are seen within a tick.
//  4. Clear on fence or shutdown.
//  5. A miss is the ingress's usual not_serving refusal (ADR-093 reroute is unchanged).
//  6. Staleness watchdog: a set not replaced within staleAfter answers nothing.
type ServingSet struct {
	staleAfter time.Duration
	now        func() time.Time

	mu        sync.Mutex
	serving   map[string]int64 // replica ID → generation
	withdrawn map[string]bool
	refreshed time.Time // zero: never refreshed, or cleared
	reads     uint64    // last read sequence handed out by Begin
	applied   uint64    // newest read applied by Replace
}

// Errors the serving check returns; the ingress maps any of them to not_serving.
var (
	ErrNotServingHere   = errors.New("appdir: replica generation is not serving here")
	ErrServingSetStale  = errors.New("appdir: serving set is stale; refusing until the agent reconciles")
	errInvalidStaleness = errors.New("appdir: serving set staleness bound must be positive")
)

// NewServingSet builds an empty set (rule 1) whose answers expire staleAfter after the last
// reconcile (rule 6). ADR-117 sets it to three agent ticks.
func NewServingSet(staleAfter time.Duration) (*ServingSet, error) {
	if staleAfter <= 0 {
		return nil, errInvalidStaleness
	}
	return &ServingSet{staleAfter: staleAfter, now: time.Now, serving: map[string]int64{}, withdrawn: map[string]bool{}}, nil
}

// Serving is the ingress check: exactly this replica at exactly this generation, from a set
// refreshed recently enough. It makes no network call.
func (s *ServingSet) Serving(_ context.Context, replica string, generation int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshed.IsZero() || s.now().Sub(s.refreshed) > s.staleAfter {
		return ErrServingSetStale
	}
	if g, ok := s.serving[replica]; ok && g == generation {
		return nil
	}
	return ErrNotServingHere
}

// Begin numbers a directory read before it is sent. Replace applies a read only if no newer one
// was applied, so a reconcile that read before a recycle finished cannot undo the recycle's own
// refresh.
func (s *ServingSet) Begin() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.reads
}

// Replace rebuilds the set from the agent's own directory rows (rule 3): every ready replica,
// at its directory generation, except one the agent has withdrawn and not yet readmitted.
// Withdrawals for replicas no longer in the rows are forgotten. read is the number Begin gave
// before the rows were read; an older read than one already applied is ignored.
func (s *ServingSet) Replace(read uint64, rows []Replica) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if read <= s.applied {
		return
	}
	s.applied = read
	next := make(map[string]int64, len(rows))
	present := make(map[string]bool, len(rows))
	for _, r := range rows {
		present[r.ID] = true
		if r.State == StateReady && !s.withdrawn[r.ID] {
			next[r.ID] = r.Generation
		}
	}
	for id := range s.withdrawn {
		if !present[id] {
			delete(s.withdrawn, id)
		}
	}
	s.serving = next
	s.refreshed = s.now()
}

// Withdraw removes a replica before the agent moves it out of ready (rule 2) and keeps
// refreshes from re-adding it.
func (s *ServingSet) Withdraw(replica string) {
	if replica == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.serving, replica)
	s.withdrawn[replica] = true
}

// Readmit allows a withdrawn replica back, once the directory has acknowledged it ready again
// (after a recycle). It becomes serving on the next Replace, at the directory's generation.
func (s *ServingSet) Readmit(replica string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.withdrawn, replica)
}

// Clear empties the set and marks it never refreshed, so every check refuses (rule 4).
func (s *ServingSet) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serving = map[string]int64{}
	s.refreshed = time.Time{}
}

// ServingCheck selects how a prepared worker's ingress confirms the serving replica.
type ServingCheck string

const (
	// ServingCheckDirectory asks the control plane on every request. Kept as an explicit
	// fallback and for comparison runs.
	ServingCheckDirectory ServingCheck = "directory"
	// ServingCheckLocal answers from the agent's ServingSet (ADR-117). The prepared worker's
	// default since 2026-12-06 (Plan 31 M0): all six rules have tests and Phase 2b compared
	// both checks on one paid stack.
	ServingCheckLocal ServingCheck = "local"
)
