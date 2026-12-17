package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// RealtimeBilling is the directory's realtime.SessionBilling (ADR-151 §11): per-second session
// charges on the shared credit ledger.
type RealtimeBilling struct {
	store *Store
}

var _ realtime.SessionBilling = RealtimeBilling{}

// RealtimeBilling returns the store's realtime.SessionBilling.
func (s *Store) RealtimeBilling() RealtimeBilling { return RealtimeBilling{store: s} }

// Admit implements realtime.SessionBilling.
func (b RealtimeBilling) Admit(ctx context.Context, a realtime.BillingAdmission) (realtime.Account, error) {
	acct, err := b.store.AdmitSession(ctx, SessionAdmission{
		SessionID: a.SessionID, PayerOrgID: a.PayerOrgID, OwnerOrgID: a.OwnerOrgID, App: a.App,
		ModelRef: a.ModelRef, Revision: a.Revision, PriceMicrosPerMinute: a.PriceMicrosPerMinute,
		MaxSessionSeconds: int64(a.MaxSessionSeconds), MaxSpendMicros: a.MaxSpendMicros,
		Purpose: string(a.Purpose), PlaygroundUserID: a.PlaygroundUserID, EndUserID: a.EndUserID,
	})
	return realtimeAccount(acct), realtimeError(err)
}

// Start implements realtime.SessionBilling.
func (b RealtimeBilling) Start(ctx context.Context, sessionID string, billableFrom time.Time) error {
	return realtimeError(b.store.StartSession(ctx, sessionID, billableFrom))
}

// Accrue implements realtime.SessionBilling.
func (b RealtimeBilling) Accrue(ctx context.Context, sessionID string, cumSeconds int64) (realtime.Account, error) {
	acct, err := b.store.AccrueSession(ctx, sessionID, cumSeconds)
	return realtimeAccount(acct), realtimeError(err)
}

// Settle implements realtime.SessionBilling.
func (b RealtimeBilling) Settle(ctx context.Context, sessionID string) (realtime.Account, error) {
	acct, err := b.store.SettleSession(ctx, sessionID)
	return realtimeAccount(acct), realtimeError(err)
}

// realtimeAccount converts the payer's view. BurnMicrosPerMinute is the organization's total
// burn, sessions and GPU compute, because the floor it is compared with is set by both
// (ADR-151 §11.7): the gateway's time to the floor is then right when GPU apps also run.
func realtimeAccount(a SessionAccount) realtime.Account {
	return realtime.Account{
		Regime: realtime.Regime(a.Regime), BalanceMicros: a.BalanceMicros, FloorMicros: a.FloorMicros,
		BurnMicrosPerMinute: a.BurnMicrosPerMinute, HoldRemainingMicros: a.HoldRemainingMicros,
		ChargedMicros: a.ChargedMicros,
	}
}

// realtimeError maps the store's refusals to the /v1/realtime errors; anything else stays an
// internal failure (503).
func realtimeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrInsufficientCredit):
		return realtime.ErrInsufficientCredit
	case errors.Is(err, ErrSpendLimitReached):
		return realtime.ErrSpendLimitReached
	case errors.Is(err, ErrConcurrencyLimit):
		return realtime.ErrConcurrencyLimit
	}
	return err
}
