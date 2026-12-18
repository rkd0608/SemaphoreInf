package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The console's realtime billing read (Plan 39 R5b): what the playground's limits card, the
// paused-playground panel and the funnel need beside the credit account. It only reads.

// FreePlaygroundStatus is the free playground's kill switch as one caller sees it: paying
// organizations are never affected, so it is always open to them.
type FreePlaygroundStatus struct {
	Open      bool       `json:"open"`
	ReopensAt *time.Time `json:"reopens_at,omitempty"`
}

// SignupCreditStatus is the signed-in user's one-time free credit (ADR-151 §11.8).
type SignupCreditStatus struct {
	Granted   bool       `json:"granted"`
	OrgID     string     `json:"org_id,omitempty"`
	GrantedAt *time.Time `json:"granted_at,omitempty"`
	Micros    int64      `json:"micros"`
}

// ModelMinutes is one catalog model's connected time this UTC month for the organization.
type ModelMinutes struct {
	Model   string  `json:"model"`
	Seconds int64   `json:"seconds"`
	Minutes float64 `json:"minutes"`
	Micros  int64   `json:"charged_micros"`
}

// RealtimeBillingStatus extends GET /v1/orgs/{org}/billing when the playground is enabled.
type RealtimeBillingStatus struct {
	// PlaygroundSecondsLeftToday is set for a signed-in user of a strict organization: their
	// free playground time left this UTC day (Plan 39 §9a, 30 minutes).
	PlaygroundSecondsLeftToday *int64               `json:"playground_seconds_left_today,omitempty"`
	FreePlayground             FreePlaygroundStatus `json:"free_playground"`
	// Funnel signals (Plan 39 §9a): the first paid top-up and the first keyed API session.
	FirstPaidAt       *time.Time          `json:"first_paid_at"`
	FirstAPISessionAt *time.Time          `json:"first_api_session_at"`
	SignupCredit      *SignupCreditStatus `json:"signup_credit,omitempty"`
	ModelMinutes      []ModelMinutes      `json:"model_minutes_this_month"`
}

// RealtimeBillingStatus reads the console's realtime billing fields for org.
func (s *Store) RealtimeBillingStatus(ctx context.Context, token, org string) (RealtimeBillingStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	out := RealtimeBillingStatus{ModelMinutes: []ModelMinutes{}}
	err := s.orgTx(ctx, token, org, OrgReadUsage, false, func(tx pgx.Tx, actor orgActor) error {
		err := tx.QueryRow(ctx, `SELECT first_paid_at FROM app_org_credit_accounts WHERE org_id=$1`, org).Scan(&out.FirstPaidAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("first paid: %w", err)
		}
		out.FreePlayground = FreePlaygroundStatus{Open: true}
		if out.FirstPaidAt == nil {
			if out.FreePlayground, err = freePlaygroundStatus(ctx, tx); err != nil {
				return err
			}
			if actor.kind == "human" {
				left, err := playgroundSecondsLeft(ctx, tx, actor.id)
				if err != nil {
					return fmt.Errorf("playground seconds: %w", err)
				}
				out.PlaygroundSecondsLeftToday = &left
			}
		}
		if actor.kind == "human" {
			if out.SignupCredit, err = signupCreditStatus(ctx, tx, actor.id); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `
SELECT min(admitted_at) FROM app_session_billing
WHERE payer_org_id=$1 AND purpose='api' AND billable_from IS NOT NULL`, org).Scan(&out.FirstAPISessionAt); err != nil {
			return fmt.Errorf("first api session: %w", err)
		}
		out.ModelMinutes, err = monthModelMinutes(ctx, tx, org)
		return err
	})
	return out, err
}

func freePlaygroundStatus(ctx context.Context, tx pgx.Tx) (FreePlaygroundStatus, error) {
	err := freePlaygroundOpen(ctx, tx)
	if err == nil {
		return FreePlaygroundStatus{Open: true}, nil
	}
	if errors.Is(err, ErrFreePlaygroundClosed) {
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return FreePlaygroundStatus{}, err
		}
		reopens := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		return FreePlaygroundStatus{Open: false, ReopensAt: &reopens}, nil
	}
	return FreePlaygroundStatus{}, fmt.Errorf("free playground: %w", err)
}

func signupCreditStatus(ctx context.Context, tx pgx.Tx, user string) (*SignupCreditStatus, error) {
	out := &SignupCreditStatus{Micros: SignupCreditMicros}
	err := tx.QueryRow(ctx, `SELECT org_id, granted_at FROM app_signup_credits WHERE user_id=$1`, user).Scan(&out.OrgID, &out.GrantedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("signup credit: %w", err)
	}
	out.Granted = true
	return out, nil
}

func monthModelMinutes(ctx context.Context, tx pgx.Tx, org string) ([]ModelMinutes, error) {
	rows, err := tx.Query(ctx, `
SELECT model, sum(charged_seconds)::bigint, sum(charged_micros)::bigint FROM app_session_billing
WHERE payer_org_id=$1 AND model <> ''
  AND admitted_at >= date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
GROUP BY model ORDER BY model`, org)
	if err != nil {
		return nil, fmt.Errorf("model minutes: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ModelMinutes, error) {
		var m ModelMinutes
		err := r.Scan(&m.Model, &m.Seconds, &m.Micros)
		m.Minutes = float64(m.Seconds) / 60
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("model minutes: %w", err)
	}
	return out, nil
}
