package gateway

import (
	"sync/atomic"
	"time"
)

// Minter mints session_time values from a wall-clock-free monotonic source. Plan 02 §5:
// session_clock_ns is gateway-assigned, monotonic per session activation, NEVER wall-clock
// derived — F27 (and CH-25) is about surviving server wall-clock skew, not about timestamps.
type Minter interface {
	// NowMonotonicNS returns monotonic nanoseconds since the anchor this instance owns.
	NowMonotonicNS() uint64
}

// MonoClock anchors one time.Now reading at construction and reports elapsed nanoseconds
// since. time.Since subtracts monotonic-clock deltas only, so NTP steps can never move the
// stream backwards (F27) and no wall reading ever leaks into the event stream.
type MonoClock struct{ anchor time.Time }

// NewMonoClock anchors a fresh monotonic clock at "now" — the session-activation moment for
// the stream it will serve.
func NewMonoClock() MonoClock { return MonoClock{anchor: time.Now()} }

// NowMonotonicNS implements Minter.
func (m MonoClock) NowMonotonicNS() uint64 {
	// nooplint-off reason: time.Since deliberately uses the monotonic reading (F27).
	return uint64(time.Since(m.anchor))
}

// boxedClock lets the per-session clock anchor be swapped atomically on resume without
// splitting the monotonic guarantee across goroutines (02 §5: monotonic per session).
type boxedClock struct{ m Minter }

// streamStamp mints the (seq, session_clock_ns) pair every Envelope requires (plan 02 §5).
// seq is monotonic per (session, lease_epoch) — the I3 at-least-once + dedupe key material;
// session_clock_ns is monotonic per session activation and strictly increasing even if the
// injected Minter lurches (defense against careless test clocks, and F27 belt-and-braces).
type streamStamp struct {
	clock atomic.Pointer[boxedClock]
	seq   atomic.Uint64 // last minted seq on the current epoch's stream
	lastc atomic.Uint64 // last minted session_clock_ns
}

func newStreamStamp(c Minter) *streamStamp {
	s := &streamStamp{}
	s.clock.Store(&boxedClock{m: c})
	return s
}

// mint returns the NEXT (seq, session_clock_ns) for the stream. Single-space per epoch:
// the counter is shared by both relay directions (client chunks + runner outputs), which
// keeps the (session, epoch) seq space globally ordered — plan 02 §5.
func (s *streamStamp) mint() (seq uint64, clockNS uint64) {
	seq = s.seq.Add(1)
	t := s.clock.Load().m.NowMonotonicNS()
	for {
		old := s.lastc.Load()
		if t <= old {
			t = old + 1 // strictly greater than everything minted before it (I2-style discipline)
		}
		if s.lastc.CompareAndSwap(old, t) {
			return seq, t
		}
	}
}
