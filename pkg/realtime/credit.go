package realtime

import (
	"math"
	"time"
)

// Credit timing rules (ADR-151 §11.4).
const (
	// LowCreditWindow: warn when under about this much of the burn is left.
	LowCreditWindow = 5 * time.Minute
	// CutMargin is the going-away notice before a credit cut, and the least a paying org is
	// given before its floor.
	CutMargin = 10 * time.Second
)

// CreditState is what the gateway knows after an admission or accrual.
type CreditState struct {
	Account              Account
	PriceMicrosPerMinute int64
	// MaxSpendMicros is the session's own cap; 0 means none.
	MaxSpendMicros int64
}

// CreditDecision is what the gateway does next, decided locally with no further read.
type CreditDecision struct {
	// Low: send credits_low (once; re-armed when a later decision is not Low).
	Low bool
	// Cut: send going_away (insufficient_credit) now and end the session after TimeLeft.
	Cut bool
	// TimeLeft is the estimated time until the session must end for credit; valid when Low or
	// Cut. It is never more than about a year.
	TimeLeft time.Duration
}

const maxTimeLeft = 365 * 24 * time.Hour

// DecideCredit applies ADR-151 §11.4 to one session. horizon is the time until the next
// accrual (60 s): a session whose limit falls before horizon + CutMargin is cut now, with
// notice.
//
//   - Paying: low when balance < 5 × burn; the cut comes when the balance would reach the
//     floor at the current burn, given at least CutMargin.
//   - Strict: low when the hold covers under 5 minutes; the cut comes exactly when the hold is
//     used up.
//   - Any: the cut comes when the session's own charge would reach MaxSpendMicros.
func DecideCredit(s CreditState, horizon time.Duration) CreditDecision {
	price := s.PriceMicrosPerMinute
	if price <= 0 {
		return CreditDecision{}
	}
	left := maxTimeLeft
	low := false
	floorBound := false
	switch s.Account.Regime {
	case RegimePaying:
		burn := max(s.Account.BurnMicrosPerMinute, price)
		low = s.Account.BalanceMicros < 5*burn
		if t := minutesOf(s.Account.BalanceMicros-s.Account.FloorMicros, burn); t < left {
			left, floorBound = t, true
		}
	case RegimeStrict:
		t := minutesOf(s.Account.HoldRemainingMicros, price)
		low = t < LowCreditWindow
		left = min(left, t)
	}
	if s.MaxSpendMicros > 0 {
		if t := minutesOf(s.MaxSpendMicros-s.Account.ChargedMicros, price); t < left {
			left, floorBound = t, false
		}
	}
	cut := left <= horizon+CutMargin
	if cut && floorBound {
		left = max(left, CutMargin)
	}
	return CreditDecision{Low: low || cut, Cut: cut, TimeLeft: left}
}

// minutesOf is how long micros last at perMinute, rounded down to the millisecond.
func minutesOf(micros, perMinute int64) time.Duration {
	if micros <= 0 {
		return 0
	}
	seconds := float64(micros) / float64(perMinute) * 60
	if seconds >= maxTimeLeft.Seconds() || math.IsInf(seconds, 0) {
		return maxTimeLeft
	}
	return time.Duration(seconds*1000) * time.Millisecond
}
