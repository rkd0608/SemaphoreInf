package gateway

// Consistent-hash pinning + the pure rebinding decision (plan 02 §1/§11): "Sessions pin to
// one gateway for their lifetime (consistent hash on session_id). Gateway crash ⇒ clients
// reconnect to any gateway ⇒ directory knows the rebinding."
//
// The DECISION is pure and table-tested; the actual rebind registration is a seam (no real
// control plane yet in Wave 2 — see README wiring notes).

import (
	"sort"
)

// Ring is a consistent hash ring for gateway pinning. Zero alloc on lookup; virtual replicas
// smooth the ring so pin decisions stay stable across small membership churn.
type Ring struct {
	slots  []ringSlot
	hasher func(string, byte) uint64
}

type ringSlot struct {
	h    uint64
	node string
}

// FNV-1a 64 — stable, dependency-free, general-purpose; NOT cryptographic (pinning targets
// regularity across subnets, not secret-keeping — ADR-013 wall, not plan 15 security).
func fnv1a(s string, salt byte) uint64 {
	const (
		offset64 uint64 = 0xcbf29ce484222325
		prime64  uint64 = 0x00000100000001b3
	)
	h := uint64(offset64) ^ uint64(salt)
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= prime64
	}
	return h
}

// NewRing builds the ring; virtualReplicas is per node (default via NewRingDefault).
func NewRing(nodeIDs []string, virtualReplicas int) *Ring {
	if virtualReplicas < 1 {
		virtualReplicas = 1
	}
	r := &Ring{hasher: fnv1a, slots: make([]ringSlot, 0, len(nodeIDs)*virtualReplicas)}
	for _, id := range nodeIDs {
		for rep := range virtualReplicas {
			r.slots = append(r.slots, ringSlot{h: fnv1a(id, byte(rep)), node: id})
		}
	}
	sort.Slice(r.slots, func(i, j int) bool {
		if r.slots[i].h == r.slots[j].h {
			return r.slots[i].node < r.slots[j].node // tie-break: deterministic ring under equal hashes
		}
		return r.slots[i].h < r.slots[j].h
	})
	return r
}

// Owner returns the pinned gateway for a session id, or "" for an empty ring.
func (r *Ring) Owner(sessionID string) string {
	if len(r.slots) == 0 {
		return ""
	}
	h := r.hasher(sessionID, 0)
	i := sort.Search(len(r.slots), func(i int) bool { return r.slots[i].h >= h })
	if i == len(r.slots) {
		i = 0 // wrap — continuity around the ring
	}
	return r.slots[i].node
}

// RebindDecision is the pure reconnect-rebinding verdict of plan 02 §1/§11 + CH-02/CH-03/CH-17.
type RebindDecision int8

const (
	// RebindAcceptSelf: the ring pins the session to this gateway (hash home) — accept.
	RebindAcceptSelf RebindDecision = iota
	// RebindAdoptSelf: the directory rebinding consult names this gateway as owner (F3/F4:
	// “directory knows the rebinding”) — accept. The consult wins over the stale ring.
	RebindAdoptSelf
	// RebindDeferPeer: ring or consult names ANOTHER gateway — do not double-claim (the exact
	// CH-17 ghost class; epoch fencing would clean it later, but refusing is cleaner).
	RebindDeferPeer
	// RebindRejectUnknown: neither ring nor consult yields an owner — refuse honestly.
	RebindRejectUnknown
)

// DecideRebind is the PURE rebinding function (testable; no I/O; called per reconnect).
//
// Precedence: a populated directory consult beats the ring (it is the fresher wire); a silent
// consult falls back to the ring; both silent ⇒ reject. Accepting requires SOME source to
// name this gateway. Parameter semantics: empty ringOwner = no ring installed; empty
// directoryOwner = consult returned unknown. The session id itself participates upstream
// (ringOwner := ring.Owner(sessionID)); the function stays a pure verdict over the inputs.
func DecideRebind(selfID, ringOwner, directoryOwner string) RebindDecision {
	switch {
	case directoryOwner == "" && ringOwner == "":
		return RebindRejectUnknown
	case directoryOwner != "":
		if directoryOwner == selfID {
			return RebindAdoptSelf
		}
		return RebindDeferPeer
	case ringOwner == selfID:
		return RebindAcceptSelf
	default:
		return RebindDeferPeer
	}
}
