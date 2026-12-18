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
SELECT balance_micros, held_micros, credit_limit_micros, monthly_limit_micros, first_paid_at, credit_low_warned_at,
       CASE WHEN month_start = `+currentMonthSQL+` THEN month_spent_micros ELSE 0 END
FROM app_org_credit_accounts WHERE org_id=$1`, org).
		Scan(&p.balance, &p.held, &p.creditLimit, &p.monthlyLimit, &firstPaid, &p.warnedAt, &p.monthSpent)
	if err != nil {
		return p, err
	}
	p.regime = RegimeStrict
	if firstPaid != nil {
		p.regime = RegimePaying
	}
	return p, nil
}

// currentMonthSQL is the UTC month a month_spent_micros counter belongs to.
const currentMonthSQL = `date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC')::date`

// debitCredit takes a charge from the organization's balance, releases held of its holds, and
// adds the charge to this month's spend; a strict organization's charge also counts toward
// today's platform-wide free-credit spend. It runs under the account row lock.
func debitCredit(ctx context.Context, tx pgx.Tx, org string, charged, released int64) error {
	var strict bool
	err := tx.QueryRow(ctx, `
UPDATE app_org_credit_accounts SET balance_micros=balance_micros-$2, held_micros=held_micros-$3,
  month_spent_micros=CASE WHEN month_start=`+currentMonthSQL+` THEN month_spent_micros+$2 ELSE $2 END,
  month_start=`+currentMonthSQL+`, updated_at=clock_timestamp()
WHERE org_id=$1 RETURNING first_paid_at IS NULL`, org, charged, released).Scan(&strict)
	if err != nil || !strict {
		return err
	}
	return recordFreeSpend(ctx, tx, org, charged)
}

// effectiveFloor is the lowest balance the organization may reach now: its regime's floor, or
// higher where the monthly spending limit would be reached first. The gateway's cut-off at the
// floor then also enforces the monthly limit mid-session.
func effectiveFloor(p creditPolicy, burnPerMinute int64) int64 {
	floor := CreditFloor(p.regime, burnPerMinute, p.creditLimit)
	if p.monthlyLimit != nil {
		// Spending (balance − held − floor) more would pass the limit by exactly that excess.
		floor = max(floor, p.balance-*p.monthlyLimit+p.monthSpent)
	}
	return floor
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
	// Allocations the meter has not priced yet burn at the price in effect for their GPU type.
	rows, err := tx.Query(ctx, `
SELECT a.app, a.reservation, COALESCE(p.micros_per_gpu_hour,0)
FROM app_allocations a
JOIN app_organizations o ON o.org_id=a.org_id
LEFT JOIN app_gpu_prices p ON p.price_id=a.billing_price_id
WHERE a.org_id=$1 AND a.billable_from IS NOT NULL AND o.compute_billing_from IS NOT NULL
  AND a.state NOT IN ('terminated','absent','failed')
ORDER BY a.app`, org)
	if err != nil {
		return b, err
	}
	type running struct {
		app, gpuType string
		gpus, price  int64
	}
	var live []running
	var unpriced []string
	for rows.Next() {
		var r running
		var reservation string
		if err := rows.Scan(&r.app, &reservation, &r.price); err != nil {
			rows.Close()
			return b, err
		}
		var units reservationUnits
		if json.Unmarshal([]byte(reservation), &units) != nil || units.GPUCount <= 0 {
			// The meter reports a malformed reservation; here it only adds no burn.
			continue
		}
		r.gpus, r.gpuType = int64(units.GPUCount), units.GPUType
		if r.price == 0 {
			unpriced = append(unpriced, r.gpuType)
		}
		live = append(live, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return b, err
	}
	current := map[string]int64{}
	if len(unpriced) > 0 {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT ON (gpu_type) gpu_type, micros_per_gpu_hour FROM app_gpu_prices
WHERE gpu_type = ANY($1) AND effective_from <= clock_timestamp() ORDER BY gpu_type, effective_from DESC`, unpriced)
		if err != nil {
			return b, err
		}
		for rows.Next() {
			var gpuType string
			var price int64
			if err := rows.Scan(&gpuType, &price); err != nil {
				rows.Close()
				return b, err
			}
			current[gpuType] = price
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return b, err
		}
	}
	seen := map[string]bool{}
	for _, r := range live {
		if r.price == 0 {
			r.price = current[r.gpuType]
		}
		if r.price == 0 {
			continue // no price yet: free, and nothing to suspend for
		}
		b.computePerMinute += ComputeChargeMicros(r.gpus, time.Minute, r.price)
		if !seen[r.app] {
			seen[r.app] = true
			b.computeApps = append(b.computeApps, r.app)
		}
	}
	return b, nil
}

// applyCreditPolicy warns once when credit runs low and suspends billed GPU apps before the
// floor, from the balance after this transaction's charges. It returns what it read, so the
// caller answers from the same numbers. report may be nil.
func applyCreditPolicy(ctx context.Context, tx pgx.Tx, org string, report *ComputeMeterReport) (creditPolicy, orgBurn, error) {
	p, err := readCreditPolicy(ctx, tx, org)
	if err != nil {
		return p, orgBurn{}, err
	}
	burn, err := readOrgBurn(ctx, tx, org)
	if err != nil {
		return p, burn, err
	}
	return p, burn, enforceCreditPolicy(ctx, tx, org, p, burn, report)
}

func enforceCreditPolicy(ctx context.Context, tx pgx.Tx, org string, p creditPolicy, burn orgBurn, report *ComputeMeterReport) error {
	total := burn.total()
	floor := effectiveFloor(p, total)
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
	if room-next > 0 {
		return nil
	}
	return suspendBilledApps(ctx, tx, org, burn.computeApps, report)
}
