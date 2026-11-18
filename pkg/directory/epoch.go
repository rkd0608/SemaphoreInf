package directory

import (
	"errors"
	"strconv"
	"time"
)

// EpochReason enumerates reason-coded ownership transitions (fail-fast-with-reason, plan 06 §1.5).
type EpochReason string

const (
	ReasonSessionCreate EpochReason = "session_create"
	ReasonClientResume  EpochReason = "client_resume"
	ReasonLeaseExpiry   EpochReason = "lease_expiry"
	ReasonReassign      EpochReason = "reassignment"
	ReasonAdminKill     EpochReason = "admin_kill"
)

// Epoch is one ownership generation of a session. Append-only, strictly increasing per
// session (invariant I2). ownership fencing: any output/metering by a runner that cannot
// prove it holds THIS epoch is dropped at three independent layers.
type Epoch struct {
	SessionID   string
	Epoch       uint64
	OwnerAgent  string
	OwnerRunner string
	Reason      EpochReason
	LeasedAt    time.Time
	ExpiresAt   time.Time
}

// ExpiredAt reports whether the lease has lapsed at now (I4 trigger for runner self-fencing).
func (e Epoch) ExpiredAt(now time.Time) bool { return !now.Before(e.ExpiresAt) }

// Sentinel errors. Callers MUST treat ErrStaleEpoch as "lost the CAS race" — the only
// recoverable writer outcome is to re-read Current and restart admission (per plan 02 §2.4).
var (
	ErrStaleEpoch     = errors.New("directory: stale lease_epoch (CAS lost)")
	ErrUnknownSession = errors.New("directory: unknown session")
	ErrNotOwner       = errors.New("directory: caller is not the lease owner")
)

// StaleEpochError carries the machine-readable divergence so callers can react without a
// second read. errors.Is(err, ErrStaleEpoch) is true by construction.
type StaleEpochError struct {
	SessionID string
	Expected  uint64
	Current   uint64
}

func (e *StaleEpochError) Error() string {
	return "directory: stale lease_epoch for session " + e.SessionID +
		", expected " + strconv.FormatUint(e.Expected, 10) + ", current " + strconv.FormatUint(e.Current, 10)
}

func (e *StaleEpochError) Is(target error) bool { return target == ErrStaleEpoch }
