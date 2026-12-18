package appdir

import (
	"context"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const (
	defaultScaleReaction = 3 * time.Second
	// admissionWaiterWindow is how long a recorded waiter lives before the waiting session
	// refreshes it. It only keeps demand visible to the scaler; it bounds no wait.
	admissionWaiterWindow = 30 * time.Second
	// outlookEvery spaces the directory reads that decide whether capacity is coming.
	outlookEvery = 500 * time.Millisecond
)

// admissionWait decides how long one session keeps waiting for a slot (ADR-090): while the
// app has capacity coming, up to the client's deadline and any operator ceiling. With nothing
// coming it allows the controller one reaction window, then refuses, unless the client stated
// its own deadline: such a session waits in line for a busy slot up to that deadline
// (ADR-090 amendment of 2026-11-21).
type admissionWait struct {
	g                  *Gateway
	app                string
	deadline, ceiling  time.Time
	idleSince, checked time.Time
	typical            time.Duration
	// idle is true when the last outlook read found nothing coming.
	idle      bool
	capacity  *capacityWaiter
	durableID string
	// started is when the admission began; rideUntil and shortUntil bound the failover ride
	// and the short wait (admission_resilience.go) once first used.
	started, rideUntil, shortUntil time.Time
}

func (g *Gateway) newAdmissionWait(ctx context.Context, app string) *admissionWait {
	now := time.Now()
	w := &admissionWait{g: g, app: app, started: now}
	if wait, ok := appcontrol.MaxWait(ctx); ok {
		w.deadline = now.Add(wait)
	}
	if g.cfg.QueueTimeout > 0 {
		w.ceiling = now.Add(g.cfg.QueueTimeout)
	}
	return w
}

// waiterUntil is the expiry for a grant claim's waiter row, refreshed each attempt.
func (w *admissionWait) waiterUntil() time.Time {
	until := time.Now().Add(admissionWaiterWindow)
	for _, bound := range []time.Time{w.deadline, w.ceiling} {
		if !bound.IsZero() && bound.Before(until) {
			until = bound
		}
	}
	return until
}

// expired refuses once the client's deadline or the operator's ceiling has passed.
func (w *admissionWait) expired() error {
	now := time.Now()
	if (!w.deadline.IsZero() && now.After(w.deadline)) || (!w.ceiling.IsZero() && now.After(w.ceiling)) {
		if w.idle {
			return w.refuse(appcontrol.CapacityBusy)
		}
		return w.refuse(appcontrol.CapacityStarting)
	}
	return nil
}

// observe re-reads the outlook at most every outlookEvery and refuses when nothing has been
// coming for the reaction window, unless the client set a deadline: then the session keeps its
// place in line until expired refuses it. A failed read keeps waiting; the deadline still applies.
func (w *admissionWait) observe(ctx context.Context) error {
	now := time.Now()
	if now.Sub(w.checked) < outlookEvery {
		return nil
	}
	w.checked = now
	outlook, err := w.sharedOutlook(ctx)
	if err != nil {
		return nil
	}
	w.typical = outlook.TypicalStart
	w.idle = !outlook.Coming
	if outlook.Coming {
		w.idleSince = time.Time{}
		return w.shortWaitRefusal(outlook, now)
	}
	if w.idleSince.IsZero() {
		w.idleSince = now
		return nil
	}
	if w.deadline.IsZero() && now.Sub(w.idleSince) >= w.g.cfg.ScaleReaction {
		return w.refuse(appcontrol.CapacityBusy)
	}
	return nil
}

// refuse estimates when to retry from the app's typical start, at least one second.
func (w *admissionWait) refuse(code string) error {
	return &appcontrol.CapacityRefusal{Code: code, RetryAfter: max(time.Second, w.typical.Round(time.Second))}
}
