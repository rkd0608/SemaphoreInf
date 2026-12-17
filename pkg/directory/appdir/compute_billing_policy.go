package appdir

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// One credit policy per organization (ADR-151 §11.7, decided): realtime session accruals and
// GPU compute charges spend the same balance, and both end here, under the account row lock.
//
//   - Strict organization (never paid; free credit only): floor 0. Sessions hold their credit at
//     admission; GPU time is charged up to what is left.
//   - Paying organization (first_paid_at set by its first Stripe top-up): no holds; the balance
//     may go to −max($25, 15 minutes of the organization's total burn).
//   - One warning, billing.credit_low, when less than 5 minutes of total burn is left above the
//     floor; re-armed when the balance recovers or credit is added.
//   - Billed GPU apps are suspended when the next minute and its 10 s margin would cross the
//     floor, or at the monthly limit. Gateways close sessions on the same numbers, from the
//     account every accrual returns.
const (
	floorMinimumMicros = int64(25_000_000)
	floorBurnMinutes   = 15
	lowCreditMinutes   = 5
	// cutoffHorizon is how far ahead a cut-off looks: the next tick plus a 10 s margin.
	cutoffHorizon = ComputeMeterInterval + 10*time.Second
)

// creditPolicy is what the policy reads from the locked account row.
type creditPolicy struct {
	regime       string
	balance      int64 // raw: negative when credit is owed
	held         int64
	creditLimit  int64
	monthlyLimit *int64
	monthSpent   int64
	warnedAt     *time.Time
}

func readCreditPolicy(ctx context.Context, tx pgx.Tx, org string) (creditPolicy, error) {
	var p creditPolicy
	var firstPaid *time.Time
	err := tx.QueryRow(ctx, `
SELECT balance_micros, held_micros, credit_limit_micros, monthly_limit_micros, first_paid_at, credit_low_warned_at
FROM app_org_credit_accounts WHERE org_id=$1`, org).
		Scan(&p.balance, &p.held, &p.creditLimit, &p.monthlyLimit, &firstPaid, &p.warnedAt)
	if err != nil {
		return p, err
	}
	p.regime = RegimeStrict
	if firstPaid != nil {
		p.regime = RegimePaying
	}
	p.monthSpent, err = monthSpend(ctx, tx, org)
	return p, err
}

// monthSpend is this calendar month's charges (Model API, compute and session), in UTC.
func monthSpend(ctx context.Context, tx pgx.Tx, org string) (int64, error) {
	var spent int64
	err := tx.QueryRow(ctx, `
SELECT COALESCE(sum(amount_micros),0)::bigint FROM app_org_credit_entries
WHERE org_id=$1 AND kind IN ('charge','compute','session')
  AND created_at>=date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, org).Scan(&spent)
	return spent, err
}

// orgBurn is the organization's current spend rate, in micro-USD per minute.
type orgBurn struct {
	sessionsPerMinute int64
	computePerMinute  int64
	computeApps       []string
}

func (b orgBurn) total() int64 { return b.sessionsPerMinute + b.computePerMinute }

// readOrgBurn sums the prices of the organization's live metered sessions (as payer) and of its
// running, priced, billed GPU allocations.
func readOrgBurn(ctx context.Context, tx pgx.Tx, org string) (orgBurn, error) {
	var b orgBurn
	if err := tx.QueryRow(ctx, `
SELECT COALESCE(sum(b.price_micros_per_minute),0)::bigint
FROM app_session_billing b JOIN app_sessions s ON s.session_id=b.session_id
WHERE b.payer_org_id=$1 AND b.settled_at IS NULL AND s.state<>'ended'`, org).Scan(&b.sessionsPerMinute); err != nil {
		return b, err
	}
	rows, err := tx.Query(ctx, `
SELECT a.app, a.reservation, p.micros_per_gpu_hour
FROM app_allocations a
JOIN app_organizations o ON o.org_id=a.org_id
JOIN app_gpu_prices p ON p.price_id=a.billing_price_id
WHERE a.org_id=$1 AND a.billable_from IS NOT NULL AND o.compute_billing_from IS NOT NULL
  AND a.state NOT IN ('terminated','absent','failed')
ORDER BY a.app`, org)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var app, reservation string
		var price int64
		if err := rows.Scan(&app, &reservation, &price); err != nil {
			return b, err
		}
		var units reservationUnits
		if json.Unmarshal([]byte(reservation), &units) != nil || units.GPUCount <= 0 {
			// The meter reports a malformed reservation; here it only adds no burn.
			continue
		}
		b.computePerMinute += ComputeChargeMicros(int64(units.GPUCount), time.Minute, price)
		if !seen[app] {
			seen[app] = true
			b.computeApps = append(b.computeApps, app)
		}
	}
	return b, rows.Err()
}

// applyCreditPolicy warns once when credit runs low and suspends billed GPU apps before the
// floor, from the balance after this transaction's charges. report may be nil.
func applyCreditPolicy(ctx context.Context, tx pgx.Tx, org string, report *ComputeMeterReport) error {
	p, err := readCreditPolicy(ctx, tx, org)
	if err != nil {
		return err
	}
	burn, err := readOrgBurn(ctx, tx, org)
	if err != nil {
		return err
	}
	total := burn.total()
	floor := CreditFloor(p.regime, total, p.creditLimit)
	room := p.balance - p.held - floor // what may still be spent before the floor
	low := total > 0 && room < lowCreditMinutes*total
	switch {
	case low && p.warnedAt == nil:
		if report != nil {
			report.Warned++
		}
		if _, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET credit_low_warned_at=clock_timestamp() WHERE org_id=$1`, org); err != nil {
			return err
		}
		if err := billingEvent(ctx, tx, org, computeLowKind, map[string]any{
			"balance_micros": p.balance, "floor_micros": floor, "burn_micros_per_minute": total, "regime": p.regime}); err != nil {
			return err
		}
	case !low && p.warnedAt != nil:
		if _, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET credit_low_warned_at=NULL WHERE org_id=$1`, org); err != nil {
			return err
		}
	}
	if len(burn.computeApps) == 0 {
		return nil
	}
	next := ComputeChargeMicros(1, cutoffHorizon, total*60) // total burn over the horizon
	limited := p.monthlyLimit != nil && p.monthSpent >= *p.monthlyLimit
	if room-next > 0 && !limited {
		return nil
	}
	return suspendBilledApps(ctx, tx, org, burn.computeApps, report)
}
