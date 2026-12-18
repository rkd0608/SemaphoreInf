package appdir

import (
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// failoverRetryDelay spaces an admission's retries after a lost database connection.
const failoverRetryDelay = 250 * time.Millisecond

// admissionCounters are one gateway's admission outcomes since it started. The process logs
// them once a minute as its admission summary, which CloudWatch metric filters turn into the
// capacity refusal ratio and breaker alarms (infra/terraform/staging/alarms.tf).
type admissionCounters struct {
	admitted, capacityRefused, otherRefused, failoverRetries atomic.Int64
}

// AdmissionCounts is a snapshot of a gateway's admission outcomes since it started.
type AdmissionCounts struct {
	Admitted        int64
	CapacityRefused int64
	OtherRefused    int64
	// BreakerOpened counts the times the admission database breaker opened (Plan 25 D3).
	BreakerOpened   int64
	FailoverRetries int64
}

// AdmissionCounts returns this gateway's admission outcomes since it started.
func (g *Gateway) AdmissionCounts() AdmissionCounts {
	out := AdmissionCounts{
		Admitted:        g.counters.admitted.Load(),
		CapacityRefused: g.counters.capacityRefused.Load(),
		OtherRefused:    g.counters.otherRefused.Load(),
		FailoverRetries: g.counters.failoverRetries.Load(),
	}
	if g.breaker != nil {
		g.breaker.mu.Lock()
		out.BreakerOpened = g.breaker.opened
		g.breaker.mu.Unlock()
	}
	return out
}

// ridingFailover reports whether this gateway rides admissions through a database failover.
func (w *admissionWait) ridingFailover() bool { return w.g.cfg.FailoverRide > 0 }

// rideLimit is the latest an admission may keep riding a failover: the ride bound from its
// start, never past the client's deadline or the operator's ceiling.
func (w *admissionWait) rideLimit() time.Time {
	if w.rideUntil.IsZero() {
		w.rideUntil = w.started.Add(w.g.cfg.FailoverRide)
	}
	until := w.rideUntil
	for _, bound := range []time.Time{w.deadline, w.ceiling} {
		if !bound.IsZero() && bound.Before(until) {
			until = bound
		}
	}
	return until
}

// failoverSpent reports whether the ride bound has passed.
func (w *admissionWait) failoverSpent() bool { return !time.Now().Before(w.rideLimit()) }

// shortWaitRefusal applies GatewayConfig.ShortWait to an outlook with capacity coming: the
// session waits only if the next replica is expected within the short wait, and for no longer
// than it. It returns nil while the session may keep waiting.
func (w *admissionWait) shortWaitRefusal(outlook AdmissionOutlook, now time.Time) error {
	limit := w.g.cfg.ShortWait
	if limit <= 0 || !outlook.Coming {
		return nil
	}
	if w.shortUntil.IsZero() {
		w.shortUntil = now.Add(limit)
	}
	if outlook.TypicalStart > 0 && !outlook.ComingSince.IsZero() {
		eta := outlook.ComingSince.Add(outlook.TypicalStart)
		if wait := eta.Sub(now); wait > limit {
			return &appcontrol.CapacityRefusal{Code: appcontrol.CapacityStarting, RetryAfter: max(time.Second, wait.Round(time.Second))}
		}
	}
	if !now.Before(w.shortUntil) {
		return w.refuse(appcontrol.CapacityStarting)
	}
	return nil
}
