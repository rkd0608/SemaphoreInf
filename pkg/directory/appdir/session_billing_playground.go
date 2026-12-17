package appdir

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Free playground limits (Plan 39 §9a, adopted 2026-12-17), on top of the payer caps:
//
//   - A free-credit-only (strict) user gets 30 playground minutes per UTC day, across sessions
//     and organizations. Admission refuses once they are used; a session's strict hold is capped
//     at the minutes left today, so the gateway's cut-off at hold exhaustion also ends it at the
//     daily limit, with no extra field in the accrual reply.
//   - A platform-wide daily ceiling on free credit spent by strict organizations. When a UTC day
//     passes it, one alert event is written and new playground sessions of strict organizations
//     are refused until the next day. Paying organizations are never affected.
const (
	// PlaygroundDailySeconds is a strict user's playground time per UTC day.
	PlaygroundDailySeconds = int64(30 * 60)
	// DefaultFreeCreditDailyCeiling is the placeholder ceiling: $100 a day, 5% of the $2,000
	// monthly catalog loss cap.
	DefaultFreeCreditDailyCeiling = int64(100_000_000)

	freeCeilingTrippedKind = "billing.free_credit_ceiling_tripped"
)

// The refusals of the free playground limits. Both are 429s the gateway answers as they are.
var (
	ErrPlaygroundDailyLimit = &realtime.Error{Status: http.StatusTooManyRequests, Code: "playground_daily_limit",
		Message: "free playground time for today is used up; it resets at 00:00 UTC, or add credit"}
	ErrFreePlaygroundClosed = &realtime.Error{Status: http.StatusTooManyRequests, Code: "free_playground_closed",
		Message: "the free playground is closed for the rest of the day (UTC); add credit to keep going"}
)

// untilNextUTCDay is the Retry-After of a daily refusal.
func untilNextUTCDay(now time.Time) time.Duration {
	next := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	return next.Sub(now).Round(time.Second)
}

// playgroundSecondsLeft is what remains of a strict user's playground time today: settled
// sessions count their settled length, live ones their time since billable_from.
func playgroundSecondsLeft(ctx context.Context, tx pgx.Tx, userID string) (int64, error) {
	var used int64
	err := tx.QueryRow(ctx, `
SELECT COALESCE(sum(CASE WHEN b.settled_at IS NOT NULL THEN b.connected_seconds
                    ELSE GREATEST(EXTRACT(epoch FROM clock_timestamp()-b.billable_from), 0)::bigint END),0)::bigint
FROM app_session_billing b
WHERE b.playground_user_id=$1 AND b.billable_from IS NOT NULL
  AND b.admitted_at >= date_trunc('day', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, userID).Scan(&used)
	return max(PlaygroundDailySeconds-used, 0), err
}

// freePlaygroundOpen refuses a strict playground admission once today's free-credit spend has
// passed the ceiling.
func freePlaygroundOpen(ctx context.Context, tx pgx.Tx) error {
	var spent, ceiling int64
	var tripped *time.Time
	err := tx.QueryRow(ctx, `
SELECT COALESCE(d.spent_micros,0), s.free_credit_daily_ceiling_micros, d.tripped_at
FROM app_billing_settings s
LEFT JOIN app_free_credit_days d ON d.day=(clock_timestamp() AT TIME ZONE 'UTC')::date
WHERE s.singleton`).Scan(&spent, &ceiling, &tripped)
	if errors.Is(err, pgx.ErrNoRows) {
		spent, ceiling, err = 0, DefaultFreeCreditDailyCeiling, nil
	}
	if err != nil {
		return err
	}
	if tripped != nil || spent >= ceiling {
		refusal := *ErrFreePlaygroundClosed
		refusal.RetryAfter = untilNextUTCDay(time.Now())
		return &refusal
	}
	return nil
}

// recordFreeSpend adds a strict organization's charge to today's free-credit spend and trips
// the kill switch, once a day, when the total passes the ceiling. The day row is a single hot
// row: strict charges across the platform serialize on it for the rest of their transaction,
// which is short (one accrual or one meter pass).
func recordFreeSpend(ctx context.Context, tx pgx.Tx, org string, amount int64) error {
	if amount <= 0 {
		return nil
	}
	var spent, ceiling int64
	var tripped *time.Time
	err := tx.QueryRow(ctx, `
INSERT INTO app_free_credit_days AS d (day, spent_micros) VALUES ((clock_timestamp() AT TIME ZONE 'UTC')::date, $1)
ON CONFLICT (day) DO UPDATE SET spent_micros = d.spent_micros + EXCLUDED.spent_micros
RETURNING spent_micros, tripped_at,
  COALESCE((SELECT free_credit_daily_ceiling_micros FROM app_billing_settings WHERE singleton), $2)`,
		amount, DefaultFreeCreditDailyCeiling).Scan(&spent, &tripped, &ceiling)
	if err != nil || tripped != nil || spent < ceiling {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_free_credit_days SET tripped_at=clock_timestamp() WHERE day=(clock_timestamp() AT TIME ZONE 'UTC')::date`); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, subject, fields) VALUES ($1,'','billing',$2)`,
		freeCeilingTrippedKind, map[string]any{"spent_micros": spent, "ceiling_micros": ceiling, "last_org": org})
	return err
}

// FreeCreditDailyCeiling reads the operator's ceiling.
func (s *Store) FreeCreditDailyCeiling(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var ceiling int64
	err := s.pool.QueryRow(ctx, `SELECT free_credit_daily_ceiling_micros FROM app_billing_settings WHERE singleton`).Scan(&ceiling)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultFreeCreditDailyCeiling, nil
	}
	return ceiling, err
}

// SetFreeCreditDailyCeiling sets the operator's ceiling. Lowering it below today's spend closes
// the free playground at once; raising it reopens it unless today's switch already tripped.
func (s *Store) SetFreeCreditDailyCeiling(ctx context.Context, micros int64) error {
	if micros < 0 || micros > MaxCreditMicros {
		return ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	_, err := s.pool.Exec(ctx, `
INSERT INTO app_billing_settings (singleton, free_credit_daily_ceiling_micros) VALUES (TRUE, $1)
ON CONFLICT (singleton) DO UPDATE SET free_credit_daily_ceiling_micros=EXCLUDED.free_credit_daily_ceiling_micros, updated_at=clock_timestamp()`, micros)
	return err
}

// ReopenFreePlayground clears today's tripped kill switch, for an operator who raised the
// ceiling after reviewing the alert.
func (s *Store) ReopenFreePlayground(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	_, err := s.pool.Exec(ctx, `UPDATE app_free_credit_days SET tripped_at=NULL WHERE day=(clock_timestamp() AT TIME ZONE 'UTC')::date`)
	return err
}
