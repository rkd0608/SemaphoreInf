package appcontrol

import (
	"context"
	"time"
)

// Public admission refusal codes (ADR-090 and Plan 25).
const (
	// CapacityBusy: every slot is held and no capacity is starting.
	CapacityBusy = "capacity_busy"
	// CapacityStarting: capacity was starting, but the wait reached the client's deadline or
	// the operator's ceiling first.
	CapacityStarting = "capacity_starting"
	// AdmissionOverloaded: the gateway is shedding admissions or the database time limit expired.
	AdmissionOverloaded = "overloaded"
)

// CapacityRefusal explains a capacity refusal: why, and when capacity is likely to be free.
// It matches ErrCapacity, so existing callers keep their handling.
type CapacityRefusal struct {
	Code       string
	RetryAfter time.Duration
}

func (r *CapacityRefusal) Error() string { return ErrCapacity.Error() + ": " + r.Code }

// Is reports the refusal as ErrCapacity.
func (r *CapacityRefusal) Is(target error) bool { return target == ErrCapacity }

// MaxClientWait bounds a client's requested admission wait.
const MaxClientWait = 24 * time.Hour

type maxWaitKey struct{}

// WithMaxWait records how long the client is willing to wait for admission. A wait outside
// (0, MaxClientWait] is ignored.
func WithMaxWait(ctx context.Context, wait time.Duration) context.Context {
	if wait <= 0 || wait > MaxClientWait {
		return ctx
	}
	return context.WithValue(ctx, maxWaitKey{}, wait)
}

// MaxWait returns the client's requested admission wait, if any.
func MaxWait(ctx context.Context) (time.Duration, bool) {
	wait, ok := ctx.Value(maxWaitKey{}).(time.Duration)
	return wait, ok
}
