package gateway

import (
	"context"
	"sync"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

// Lane is a relay priority class. Drop order (plan 02 §11, binding): heartbeat <
// best-effort deltas < control-ack — under pressure the lowest class is sacrificed first and
// the protected class never leaves as a first resort. The same three-class ladder is reused
// per direction (client→runner and runner→client); classification is a single-function
// decision (classifyIn / classifyOut), never scattered guesswork.
type Lane int

const (
	// LaneHeartbeat: keepalives / lead samples. Lowest priority — first dropped.
	LaneHeartbeat Lane = iota
	// LaneDelta: best-effort content chunks (e.g. input_audio_buffer.append).
	LaneDelta
	// LaneControlAck: the protected class — playback.ack (ADR-011 ledger binds) + typed
	// platform control events. Dropped only after every lower lane is already empty.
	LaneControlAck

	lanesLen = int(LaneControlAck) + 1
)

// evictOrder is THE drop order of plan 02 §11 — one authoritative table from the cheapest
// sacrifice to the most protected class. Wire code references it; tests key on it.
var evictOrder = [lanesLen]Lane{LaneHeartbeat, LaneDelta, LaneControlAck}

// ring is a fixed-capacity FIFO of envelope pointers. Slots are allocated once per session,
// so queue mechanics themselves contribute no per-message allocation on the hot path
// (plan 05 §6 perimeter budget).
type ring struct {
	slots   []*sessionpb.Envelope
	headIdx int
	count   int
}

func (r *ring) init(capacity int) {
	if capacity < 1 {
		capacity = 1
	}
	r.slots = make([]*sessionpb.Envelope, capacity)
}

func (r *ring) push(env *sessionpb.Envelope) {
	r.slots[(r.headIdx+r.count)%len(r.slots)] = env
	r.count++
}

func (r *ring) pop() *sessionpb.Envelope {
	env := r.slots[r.headIdx]
	r.slots[r.headIdx] = nil // hand the slot out, park empty, not garbage
	r.headIdx = (r.headIdx + 1) % len(r.slots)
	r.count--
	return env
}

// sessionBuffer is a bounded, three-lane, lock-protected frame queue. Ingress NEVER blocks
// (plan 02 §11): push either admits, evicts per the canonical drop order, or drops + counts.
type sessionBuffer struct {
	mu    sync.Mutex
	lanes [lanesLen]ring
	sigC  chan struct{} // cap-1 wake signal for the drainer; pushing never queues on it
}

// newSessionBuffer builds the bounded queue; laneCap is the per-lane frame capacity.
// Total bound = laneCap frames shared across lanes (bounded degradation, plan 06 §1.6).
func newSessionBuffer(laneCap int) *sessionBuffer {
	b := &sessionBuffer{sigC: make(chan struct{}, 1)}
	for i := range b.lanes {
		b.lanes[i].init(laneCap)
	}
	return b
}

// push implements plan 02 §11 explicitly: non-blocking ingress; when the incoming lane is
// full, evict the cheapest evictable class (scan evictOrder ascending, never evicting a
// class MORE protected than the incoming frame); when nothing cheaper exists, drop the
// incoming frame and count it (F17/F21/F23 audit trail).
func (b *sessionBuffer) push(ln Lane, env *sessionpb.Envelope, m *Metrics) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := 0
	for i := range b.lanes {
		total += b.lanes[i].count
	}
	if total >= len(b.lanes[0].slots) {
		evicted := false
		for _, cand := range evictOrder {
			if cand > ln || (ln == LaneControlAck && cand == ln) {
				break
			}
			if b.lanes[cand].count > 0 {
				b.lanes[cand].pop()
				countDrop(m, cand)
				evicted = true
				break
			}
		}
		if !evicted {
			countDrop(m, ln)
			return false
		}
	}
	b.lanes[ln].push(env)
	b.signal()
	return true
}

// pop preserves sequence order across priority classes. Priority governs eviction only.
func (b *sessionBuffer) pop() *sessionpb.Envelope {
	b.mu.Lock()
	defer b.mu.Unlock()
	chosen := -1
	var seq uint64
	for i := range b.lanes {
		r := &b.lanes[i]
		if r.count == 0 {
			continue
		}
		next := r.slots[r.headIdx].GetSeq()
		if chosen == -1 || next < seq {
			chosen, seq = i, next
		}
	}
	if chosen == -1 {
		return nil
	}
	return b.lanes[chosen].pop()
}

// signal wakes one drainer without ever blocking the pushing goroutine.
func (b *sessionBuffer) signal() {
	select {
	case b.sigC <- struct{}{}:
	default: // a drainer is already pending — one signal serves all queued frames
	}
}

// waitSig blocks until a frame lands or ctx expires. It reports whether data is waiting.
func (b *sessionBuffer) waitSig(ctx context.Context) bool {
	select {
	case <-b.sigC:
		return true
	case <-ctx.Done():
		return false
	}
}

// countDrop is the single naming point for the drop counters of plan 02 §11.
func countDrop(m *Metrics, ln Lane) {
	switch ln {
	case LaneHeartbeat:
		m.dropHeartbeat.Add(1)
	case LaneDelta:
		m.dropDelta.Add(1)
	case LaneControlAck:
		m.dropControlAck.Add(1)
	}
}
