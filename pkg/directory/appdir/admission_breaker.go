package appdir

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Plan 25 D3, P7: a circuit breaker in front of the admission database calls. When admissions
// keep failing at the database level (time limits, broken or refused connections), for example
// during a failover, the gateway stops sending them for a cooldown instead of hammering a
// database that cannot answer. Closed → open after breakerThreshold consecutive failures →
// half-open after the cooldown, when one probe goes through; its success closes the breaker,
// its failure reopens it. Refusals about the app (no capacity, quota, paused) are answers, not
// failures, and close it like a success.
const (
	breakerThreshold = 5
	breakerCooldown  = 2 * time.Second
)

type breakerState int

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

type admissionBreaker struct {
	now func() time.Time

	mu        sync.Mutex
	state     breakerState
	failures  int
	openUntil time.Time
	probing   bool
	opened    int64
}

func newAdmissionBreaker() *admissionBreaker { return &admissionBreaker{now: time.Now} }

// allow reports whether an admission may call the database now. When it may not, retryAt says
// when the breaker will let a probe through.
func (b *admissionBreaker) allow() (ok bool, retryAt time.Time) {
	if b == nil {
		return true, time.Time{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case breakerOpen:
		if b.now().Before(b.openUntil) {
			return false, b.openUntil
		}
		b.state = breakerHalfOpen
		fallthrough
	case breakerHalfOpen:
		if b.probing {
			return false, b.now().Add(breakerCooldown / 4)
		}
		b.probing = true
		return true, time.Time{}
	default:
		return true, time.Time{}
	}
}

// record reports the outcome of an allowed call. A call whose own request was cancelled or
// timed out (ctx done) says nothing about the database: it only returns a probe slot.
func (b *admissionBreaker) record(ctx context.Context, err error) {
	if b == nil {
		return
	}
	failed := databaseFailure(err)
	b.mu.Lock()
	defer b.mu.Unlock()
	wasProbe := b.state == breakerHalfOpen && b.probing
	if wasProbe {
		b.probing = false
	}
	if ctx.Err() != nil {
		return
	}
	if !failed {
		b.state, b.failures = breakerClosed, 0
		return
	}
	b.failures++
	if wasProbe || b.failures >= breakerThreshold {
		if b.state != breakerOpen {
			b.opened++
		}
		b.state, b.openUntil = breakerOpen, b.now().Add(breakerCooldown)
	}
}

// isOpen reports whether new admissions are being refused.
func (b *admissionBreaker) isOpen() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state == breakerOpen && b.now().Before(b.openUntil)
}

// databaseFailure: the database did not answer the admission (time limit, broken or refused
// connection), as opposed to answering it with a refusal.
func databaseFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// A lock wait limit is one hot row (one tenant's quota or app), not the database: counting it
	// would let one tenant's contention refuse every tenant on this gateway.
	if errors.Is(err, errAdmissionLockWait) {
		return false
	}
	if errors.Is(err, errAdmissionSlowDatabase) {
		return true
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Class 08 connection exceptions, 57P01-03 admin shutdown, crash and cannot connect now,
		// and 53300 too many connections.
		return len(pgErr.Code) == 5 && (pgErr.Code[:2] == "08" || pgErr.Code == "57P01" || pgErr.Code == "57P02" ||
			pgErr.Code == "57P03" || pgErr.Code == "53300")
	}
	return pgconn.SafeToRetry(err)
}
