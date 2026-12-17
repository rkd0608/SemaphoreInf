package realtime

import (
	"context"
	"time"
)

// Regime is the payer's credit regime (ADR-151 §11.2).
type Regime string

const (
	// RegimePaying: at least one paid top-up. No hold; the balance may go to FloorMicros.
	RegimePaying Regime = "paying"
	// RegimeStrict: free credit only. A hold is placed at admission and never exceeded.
	RegimeStrict Regime = "strict"
)

// BillingAdmission is the gateway's request to admit one metered session (ADR-151 §11.3).
// The session already holds a capacity slot (SessionID is its app_sessions id) and has not
// been dialed.
type BillingAdmission struct {
	SessionID  string
	PayerOrgID string
	// OwnerOrgID and App are the serving app's owner and name (the Semafore org's catalog app).
	OwnerOrgID, App string
	ModelRef        string
	Revision        string
	// PriceMicrosPerMinute is frozen onto the session here.
	PriceMicrosPerMinute int64
	// MaxSessionSeconds is the session's own limit, after the grant's.
	MaxSessionSeconds int
	// MaxSpendMicros is the grant's spend cap; 0 means none.
	MaxSpendMicros int64
	Purpose        Purpose
	// PlaygroundUserID is the console user of a playground grant; "" otherwise. Playground
	// users may hold one live session each.
	PlaygroundUserID string
	// EndUserID is the grant's x_semafore.end_user_id, recorded on the session; may be "".
	EndUserID string
}

// Account is the payer's view after an admission or an accrual: everything the gateway needs
// to decide warnings and cut-off locally, with no further read (ADR-151 §11.4).
type Account struct {
	Regime Regime
	// BalanceMicros is the payer's balance after this operation; may be negative for paying
	// orgs, down to FloorMicros.
	BalanceMicros int64
	// FloorMicros is the lowest balance a paying org may reach (−25_000_000 by default). Zero
	// for strict orgs.
	FloorMicros int64
	// BurnMicrosPerMinute is the sum of PriceMicrosPerMinute over the payer's live metered
	// sessions, this one included.
	BurnMicrosPerMinute int64
	// HoldRemainingMicros is what is left of this session's hold (strict orgs); 0 for paying.
	HoldRemainingMicros int64
	// ChargedMicros is this session's total charge so far.
	ChargedMicros int64
}

// SessionBilling charges metered (catalog) sessions per connected second to the payer
// (ADR-151 §11). R4-billing implements it against the shared ledger; the gateway calls it only
// for sessions whose Resolution is Metered. Every method is idempotent and safe to retry.
//
// The gateway's clock is the bill: the container never reports usage. All money is micro-USD.
type SessionBilling interface {
	// Admit checks the payer before the replica is dialed, under the payer's account row lock:
	// refuses ErrInsufficientCredit when available credit is below the price of 60 s (so
	// always at zero or below), ErrSpendLimitReached at the monthly limit, and
	// ErrConcurrencyLimit when the payer is at its live realtime session cap (default 20 per
	// org, 1 per playground user; counted by payer across all owners). On success it records
	// payer, price and regime on the session and, for strict orgs, places the hold
	// min(available, price × MaxSessionSeconds / 60, MaxSpendMicros).
	//
	// A refused session is released by the gateway as not connected; nothing is charged.
	Admit(ctx context.Context, admission BillingAdmission) (Account, error)

	// Start records billable_from: the moment the gateway relayed the first upstream frame
	// (WebSocket) or returned the SDP answer (/calls). Repeated calls keep the first value.
	Start(ctx context.Context, sessionID string, billableFrom time.Time) error

	// Accrue charges the session up to cumSeconds of connected time since billable_from, on
	// the gateway's clock: due = floor(cumSeconds × price / 60) − charged, with ledger ref
	// "session:<id>:<cumSeconds>" so a retry is a no-op. The gateway calls it every 60 s.
	Accrue(ctx context.Context, sessionID string, cumSeconds int64) (Account, error)

	// Settle makes the final charge for a session whose release is recorded, from the session
	// record alone: seconds = floor((ended_at − billable_from) / 1 s), ref
	// "session:<id>:end", and releases what is left of a strict hold. A session with no
	// billable_from, or with end_reason "unjoined", is not charged. The gateway calls it after
	// Release; the directory's session-end path runs the same settlement after a gateway loss,
	// so both produce the identical charge, once. A session not yet released is an error.
	Settle(ctx context.Context, sessionID string) (Account, error)
}
