package appdir

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Plan 25 D3: a gateway runs at most a fixed number of admission calls against the database at
// once, and the rest wait in a bounded in-memory queue, so a burst of waiting clients cannot
// occupy every pool connection or multiply database load (P4, P6). When the queue is full, a
// new arrival is refused at once with appcontrol.ErrOverloaded and Retry-After instead of
// adding load. A session already waiting in line is never shed: it keeps its place and is
// bounded by its own deadline.

const (
	// livenessReserve is how many pool connections the admission limit leaves for everything
	// else a gateway does on the main pool (sweeps, releases, probes).
	livenessReserve = 2
	// defaultQueuePerSlot sizes the queue against the concurrency: at a few milliseconds per
	// admission call, a full queue drains in well under a second.
	defaultQueuePerSlot = 32
)

// errAdmissionSlotTimeout: the wait for an admission slot reached the session's limit.
var errAdmissionSlotTimeout = errors.New("appdir: admission slot wait timed out")

type admissionLimiter struct {
	slots    chan struct{}
	queued   atomic.Int64
	maxQueue int64
	shed     atomic.Int64
}

func newAdmissionLimiter(concurrency, queue int) *admissionLimiter {
	return &admissionLimiter{slots: make(chan struct{}, max(concurrency, 1)), maxQueue: int64(max(queue, 0))}
}

// admissionLimits returns the configured limits, or defaults derived from the store's pool.
func admissionLimits(cfg GatewayConfig) (concurrency, queue int) {
	concurrency = cfg.AdmissionConcurrency
	if concurrency <= 0 {
		concurrency = 1
		if cfg.Store != nil && cfg.Store.pool != nil {
			concurrency = max(int(cfg.Store.pool.Config().MaxConns)-livenessReserve, 1)
		}
	}
	queue = cfg.AdmissionQueue
	if queue <= 0 {
		queue = concurrency * defaultQueuePerSlot
	}
	return concurrency, queue
}

// acquire takes an admission slot. A new arrival (first) is shed when the queue is full; any
// caller waits at most until until (zero: until ctx ends). The returned function releases it.
func (l *admissionLimiter) acquire(ctx context.Context, first bool, until time.Time) (func(), error) {
	select {
	case l.slots <- struct{}{}:
		return l.release, nil
	default:
	}
	if first {
		for {
			queued := l.queued.Load()
			if queued >= l.maxQueue {
				l.shed.Add(1)
				return nil, appcontrol.ErrOverloaded
			}
			if l.queued.CompareAndSwap(queued, queued+1) {
				break
			}
		}
	} else {
		l.queued.Add(1) // already-waiting sessions keep their existing retry policy
	}
	defer l.queued.Add(-1)
	var timeout <-chan time.Time
	if !until.IsZero() {
		timer := time.NewTimer(time.Until(until))
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case l.slots <- struct{}{}:
		return l.release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timeout:
		return nil, errAdmissionSlotTimeout
	}
}

func (l *admissionLimiter) release() { <-l.slots }

// slotLimit bounds one wait for an admission slot: the client's deadline or the operator
// ceiling when set, otherwise the controller reaction window.
func (w *admissionWait) slotLimit() time.Time {
	until := time.Time{}
	for _, bound := range []time.Time{w.deadline, w.ceiling} {
		if !bound.IsZero() && (until.IsZero() || bound.Before(until)) {
			until = bound
		}
	}
	if until.IsZero() {
		until = time.Now().Add(w.g.cfg.ScaleReaction)
	}
	return until
}
