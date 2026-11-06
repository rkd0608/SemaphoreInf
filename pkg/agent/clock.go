package agent

import "time"

// Clock is the injected, wall-clock-free time source every piece of agent logic runs on
// (plan 05 §2 deterministic tests; plan 06 §1.3 idempotence under injected time).
//
// Production adaptors wrap time.Now; tests use a fixed, manually advanced clock so lease
// TTLs, suspicion streaks, and restart backoff are replayed exactly (F27: fencing logic
// must never depend on wall-clock behavior).
type Clock interface {
	Now() time.Time
}

// ClockFunc adapts a plain function into a Clock (prod: ClockFunc(time.Now)).
type ClockFunc func() time.Time

// Now implements Clock.
func (f ClockFunc) Now() time.Time { return f() }

// FixedClock is a manually-advanced deterministic clock for tests and simulation.
type FixedClock struct {
	T time.Time
}

// NewFixedClock returns a FixedClock started at t.
func NewFixedClock(t time.Time) *FixedClock { return &FixedClock{T: t} }

// Now implements Clock.
func (c *FixedClock) Now() time.Time { return c.T }

// Advance moves the clock forward by d (negative steps are ignored to keep time monotonic).
func (c *FixedClock) Advance(d time.Duration) {
	if d > 0 {
		c.T = c.T.Add(d)
	}
}
