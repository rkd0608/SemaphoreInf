package appdir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Plan 25 D2: every admission transaction carries its own time limits inside the database, so a
// lock stall (F1: another transaction holding a registry, quota or organization row) becomes a
// fast typed refusal instead of a pile of connections waiting behind it.
const (
	DefaultAdmissionLockTimeout      = 500 * time.Millisecond
	DefaultAdmissionStatementTimeout = 2 * time.Second
)

// AdmissionTimeouts are the per-transaction limits an admission sets with set_config(..., true)
// (SET LOCAL): they end with the transaction.
type AdmissionTimeouts struct {
	Lock, Statement time.Duration
}

func (t AdmissionTimeouts) withDefaults() AdmissionTimeouts {
	if t.Lock <= 0 {
		t.Lock = DefaultAdmissionLockTimeout
	}
	if t.Statement <= 0 {
		t.Statement = DefaultAdmissionStatementTimeout
	}
	return t
}

func pgDuration(d time.Duration) string { return fmt.Sprintf("%dms", max(d.Milliseconds(), 1)) }

// SetAdmissionTimeouts changes the limits for later admissions; zero fields keep the defaults.
// Call it before serving.
func (s *Store) SetAdmissionTimeouts(t AdmissionTimeouts) { s.admission = t.withDefaults() }

func (s *Store) admissionTimeouts() AdmissionTimeouts { return s.admission.withDefaults() }

// errAdmissionTimedOut: an admission hit its lock or statement limit (Plan 25 D2).
// errAdmissionLockWait marks the lock limit (one hot row), errAdmissionSlowDatabase the statement
// limit (the database itself is slow); only the latter counts toward the circuit breaker.
var (
	errAdmissionTimedOut     = errors.New("appdir: admission reached its database time limit")
	errAdmissionLockWait     = errors.New("appdir: admission lock wait limit")
	errAdmissionSlowDatabase = errors.New("appdir: admission statement limit")
)

// classifyAdmissionError turns a database time limit into a typed retryable refusal: the
// gateway answers it as overloaded with Retry-After (P5). A cancelled request stays a
// cancellation.
func classifyAdmissionError(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "55P03": // lock_not_available
			return fmt.Errorf("%w: %w: %w", appcontrol.ErrOverloaded, errAdmissionTimedOut, errAdmissionLockWait)
		case "57014": // query_canceled by statement_timeout
			return fmt.Errorf("%w: %w: %w", appcontrol.ErrOverloaded, errAdmissionTimedOut, errAdmissionSlowDatabase)
		}
	}
	// TCP_USER_TIMEOUT and connection/read deadlines can fire before the request
	// context expires. Treat that missing database reply like a statement timeout,
	// so the caller gets the same retryable refusal and the breaker counts it.
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%w: %w: %w: %w", appcontrol.ErrOverloaded, errAdmissionTimedOut, errAdmissionSlowDatabase, err)
	}
	return err
}
