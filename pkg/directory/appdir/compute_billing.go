package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Compute billing (Plan 39 B8, migration 0107): every customer GPU app is charged per
// GPU-second from replica ready to allocation release, from the organization's prepaid credit.
//
// The meter runs on every API host each minute. Per organization it takes the credit account
// row lock, charges each billable allocation for the whole seconds since it was last charged and
// writes one compute entry per interval (ref-idempotent, so a repeated or concurrent tick is a
// no-op). It charges directly rather than holding ahead: the grace period (§9 Q4) lets the
// balance fall below zero by at most grace-period GPU time, so a forward hold would only block
// Model API requests without protecting anything. Out of credit it warns, starts a 15-minute
// grace and then suspends the organization's billed apps, which releases their GPUs.

const (
	// ComputeMeterInterval is how often the meter charges running GPU time.
	ComputeMeterInterval = time.Minute
	// ComputeGrace is how long GPU apps keep running at or below zero available credit.
	ComputeGrace = 15 * time.Minute
	// computeLowRunway warns when available credit covers less than this much current GPU burn.
	computeLowRunway    = 30 * time.Minute
	computeMeterTimeout = 30 * time.Second
	// computeOrgTimeout bounds one organization's pass, so a slow one never starves the rest.
	computeOrgTimeout = 10 * time.Second
	// computeLiveLag keeps a live allocation's charge this far behind now: a release whose
	// transaction commits a few seconds late is then never charged past its release time.
	computeLiveLag = 10 * time.Second

	computeLowKind       = "billing.credit_low"
	computeGraceKind     = "billing.credit_exhausted"
	computeSuspendedKind = "billing.apps_suspended"
	// ComputeSuspendReason names why the meter suspended an organization's apps.
	ComputeSuspendReason = "insufficient_credits"
)

var (
	// ErrGPUPriceInvalid is a malformed price or one below the 40% margin floor.
	ErrGPUPriceInvalid = errors.New("appdir: a GPU price needs a type, a positive price at least 5/3 of its reviewed cost, and an effective time not in the past")
	// ErrGPUPriceExists is a second price for one GPU type and effective time.
	ErrGPUPriceExists = errors.New("appdir: a price for this GPU type already starts at that time")
	// ErrComputeBillingInvalid is a charging start time in the past.
	ErrComputeBillingInvalid = errors.New("appdir: compute billing must start now or later, so customers get notice")
)

// GPUPrice is one customer price per GPU-hour for a GPU type, effective from a time.
type GPUPrice struct {
	ID                   string    `json:"id"`
	GPUType              string    `json:"gpu_type"`
	MicrosPerGPUHour     int64     `json:"micros_per_gpu_hour"`
	CostMicrosPerGPUHour int64     `json:"cost_micros_per_gpu_hour"`
	EffectiveFrom        time.Time `json:"effective_from"`
	Note                 string    `json:"note,omitempty"`
}

// ComputeMeterReport counts what one meter pass did.
type ComputeMeterReport struct {
	Orgs          int   `json:"orgs"`
	Charges       int   `json:"charges"`
	ChargedMicros int64 `json:"charged_micros"`
	Unpriced      int   `json:"unpriced"`
	Warned        int   `json:"warned"`
	GraceStarted  int   `json:"grace_started"`
	Suspended     int   `json:"suspended"`
	Failed        int   `json:"failed"`
}

// AddGPUPrice records a new customer price. Prices are never edited: a change is a new row.
// effective_from may not be in the past, so a price never reaches back over time already run.
func (s *Store) AddGPUPrice(ctx context.Context, p GPUPrice) (GPUPrice, error) {
	p.GPUType = strings.TrimSpace(p.GPUType)
	if p.GPUType == "" || len(p.GPUType) > 64 || p.MicrosPerGPUHour <= 0 || p.CostMicrosPerGPUHour <= 0 ||
		p.MicrosPerGPUHour > 1_000_000_000 || 3*p.MicrosPerGPUHour < 5*p.CostMicrosPerGPUHour || len(p.Note) > 500 {
		return GPUPrice{}, ErrGPUPriceInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	p.ID = "gpp_" + newHoldID()[4:]
	err := s.pool.QueryRow(ctx, `
INSERT INTO app_gpu_prices (price_id, gpu_type, micros_per_gpu_hour, cost_micros_per_gpu_hour, effective_from, note)
SELECT $1,$2,$3,$4,GREATEST($5::timestamptz, clock_timestamp()),$6
WHERE $5::timestamptz >= clock_timestamp() - interval '1 minute'
RETURNING effective_from`, p.ID, p.GPUType, p.MicrosPerGPUHour, p.CostMicrosPerGPUHour, p.EffectiveFrom, p.Note).Scan(&p.EffectiveFrom)
	if errors.Is(err, pgx.ErrNoRows) {
		return GPUPrice{}, ErrGPUPriceInvalid
	}
	if err != nil && strings.Contains(err.Error(), "app_gpu_prices_gpu_type_effective_from_key") {
		return GPUPrice{}, ErrGPUPriceExists
	}
	return p, err
}

// GPUPrices lists every price, newest first per GPU type.
func (s *Store) GPUPrices(ctx context.Context) ([]GPUPrice, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
SELECT price_id, gpu_type, micros_per_gpu_hour, cost_micros_per_gpu_hour, effective_from, note
FROM app_gpu_prices ORDER BY gpu_type, effective_from DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GPUPrice, error) {
		var p GPUPrice
		err := r.Scan(&p.ID, &p.GPUType, &p.MicrosPerGPUHour, &p.CostMicrosPerGPUHour, &p.EffectiveFrom, &p.Note)
		return p, err
	})
}

// SetComputeBilling starts charging an organization's GPU time at from (now or later), or stops
// it with nil. Stopping keeps what was charged; a later start never charges the gap.
func (s *Store) SetComputeBilling(ctx context.Context, org string, from *time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tag interface{ RowsAffected() int64 }
	if from == nil {
		tag, err = tx.Exec(ctx, `UPDATE app_organizations SET compute_billing_from=NULL WHERE org_id=$1`, org)
	} else {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT $1::timestamptz >= clock_timestamp() - interval '1 minute'`, *from).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrComputeBillingInvalid
		}
		tag, err = tx.Exec(ctx, `UPDATE app_organizations SET compute_billing_from=GREATEST($2::timestamptz, clock_timestamp()) WHERE org_id=$1`, org, *from)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	target := "off"
	if from != nil {
		target = "from " + from.UTC().Format(time.RFC3339)
	}
	if err := auditOrg(ctx, tx, org, orgActor{kind: "system", id: "operator"}, "billing.compute.set", target); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MeterCompute charges every organization with compute billing on for its GPU time since the
// last pass, then applies the low-credit warning, the grace period and suspension.
func (s *Store) MeterCompute(ctx context.Context) (ComputeMeterReport, error) {
	list, cancel := context.WithTimeout(ctx, computeMeterTimeout)
	defer cancel()
	rows, err := s.pool.Query(list, `
SELECT a.org_id FROM app_allocations a JOIN app_organizations o ON o.org_id=a.org_id
WHERE a.billable_from IS NOT NULL AND o.compute_billing_from IS NOT NULL
  AND NOT (a.state IN ('terminated','absent','failed') AND a.billed_until IS NOT NULL AND a.billed_until >= COALESCE(a.released_at, a.updated_at) - interval '1 second')
UNION
-- An organization in a warning or grace state is revisited until a top-up clears it.
SELECT org_id FROM app_org_credit_accounts WHERE compute_grace_started_at IS NOT NULL OR compute_low_warned_at IS NOT NULL
ORDER BY 1`)
	if err != nil {
		return ComputeMeterReport{}, err
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return ComputeMeterReport{}, err
	}
	var report ComputeMeterReport
	var failed []error
	for _, org := range orgs {
		// One organization that fails (a malformed reservation, a slow statement) is reported
		// and retried next minute; it never stops the others from being charged.
		orgCtx, cancel := context.WithTimeout(ctx, computeOrgTimeout)
		err := s.meterOrg(orgCtx, org, &report)
		cancel()
		if err != nil {
			report.Failed++
			failed = append(failed, fmt.Errorf("compute meter %s: %w", org, err))
			continue
		}
		report.Orgs++
	}
	return report, errors.Join(failed...)
}

type meteredAllocation struct {
	id, app, priceID, gpuType string
	gpus                      int64
	priceMicros               int64
	start, end                time.Time
	live                      bool
}

func (s *Store) meterOrg(ctx context.Context, org string, report *ComputeMeterReport) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCreditAccount(ctx, tx, org); err != nil {
		return err
	}
	allocs, now, err := billableAllocations(ctx, tx, org)
	if err != nil {
		return err
	}
	var burnPerHour int64
	billedApps := map[string]bool{}
	for _, a := range allocs {
		if a.priceID == "" && a.gpus > 0 {
			if err := freezePrice(ctx, tx, &a); err != nil {
				return err
			}
		}
		if a.priceID == "" || a.gpus <= 0 {
			report.Unpriced++
			if a.gpus > 0 && a.live {
				// A running GPU allocation with no price yet is held, not skipped: once a price
				// takes effect it is charged from that moment (never before it), so turning an
				// organization on before its GPU type is priced loses nothing later.
				continue
			}
			// CPU time, or a GPU allocation released before any price took effect: free.
			if _, err := tx.Exec(ctx, `UPDATE app_allocations SET billed_until=$2 WHERE allocation_id=$1`, a.id, a.end); err != nil {
				return err
			}
			continue
		}
		if a.live {
			burnPerHour += a.gpus * a.priceMicros
			billedApps[a.app] = true
		}
		charged, amount, err := chargeInterval(ctx, tx, org, a)
		if err != nil {
			return err
		}
		if charged {
			report.Charges++
			report.ChargedMicros += amount
		}
	}
	if err := applyCreditState(ctx, tx, org, now, burnPerHour, billedApps, report); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// billableAllocations reads the organization's allocations with uncharged billable time. The
// interval runs from the later of the last charge, first ready and the organization's charging
// start, to release (or now), cut to whole seconds.
func billableAllocations(ctx context.Context, tx pgx.Tx, org string) ([]meteredAllocation, time.Time, error) {
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, now, err
	}
	rows, err := tx.Query(ctx, `
SELECT a.allocation_id, a.app, COALESCE(a.billing_price_id,''), COALESCE(p.micros_per_gpu_hour,0),
       a.reservation,
       GREATEST(COALESCE(a.billed_until, a.billable_from), a.billable_from, o.compute_billing_from),
       CASE WHEN a.state IN ('terminated','absent','failed') THEN COALESCE(a.released_at, a.updated_at) ELSE $2::timestamptz - make_interval(secs=>$3) END,
       a.state NOT IN ('terminated','absent','failed')
FROM app_allocations a
JOIN app_organizations o ON o.org_id=a.org_id
LEFT JOIN app_gpu_prices p ON p.price_id=a.billing_price_id
WHERE a.org_id=$1 AND a.billable_from IS NOT NULL AND o.compute_billing_from IS NOT NULL
  AND NOT (a.state IN ('terminated','absent','failed') AND a.billed_until IS NOT NULL AND a.billed_until >= COALESCE(a.released_at, a.updated_at) - interval '1 second')
ORDER BY a.allocation_id
FOR UPDATE OF a`, org, now, computeLiveLag.Seconds())
	if err != nil {
		return nil, now, err
	}
	defer rows.Close()
	var out []meteredAllocation
	for rows.Next() {
		var a meteredAllocation
		var reservation string
		if err := rows.Scan(&a.id, &a.app, &a.priceID, &a.priceMicros, &reservation, &a.start, &a.end, &a.live); err != nil {
			return nil, now, err
		}
		var units reservationUnits
		if reservation != "" {
			if err := json.Unmarshal([]byte(reservation), &units); err != nil {
				return nil, now, fmt.Errorf("allocation %s reservation: %w", a.id, err)
			}
		}
		a.gpus, a.gpuType = int64(units.GPUCount), units.GPUType
		if a.end.Before(a.start) {
			a.end = a.start
		}
		// Whole seconds only: the remainder is charged on a later tick.
		a.end = a.start.Add(a.end.Sub(a.start).Truncate(time.Second))
		out = append(out, a)
	}
	return out, now, rows.Err()
}

// freezePrice fixes the price effective when the allocation's billing starts. With none in
// effect then, the first price to take effect before the interval's end is used, and billing
// starts at its effective time: GPU time before any price existed is never charged.
func freezePrice(ctx context.Context, tx pgx.Tx, a *meteredAllocation) error {
	var effective time.Time
	err := tx.QueryRow(ctx, `
(SELECT price_id, micros_per_gpu_hour, effective_from FROM app_gpu_prices
 WHERE gpu_type=$1 AND effective_from <= $2 ORDER BY effective_from DESC LIMIT 1)
UNION ALL
(SELECT price_id, micros_per_gpu_hour, effective_from FROM app_gpu_prices
 WHERE gpu_type=$1 AND effective_from > $2 AND effective_from < $3 ORDER BY effective_from LIMIT 1)
LIMIT 1`, a.gpuType, a.start, a.end).Scan(&a.priceID, &a.priceMicros, &effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if effective.After(a.start) {
		a.start = a.start.Add(effective.Sub(a.start).Truncate(time.Second) + time.Second)
		if a.end.Before(a.start) {
			a.end = a.start
		}
		a.end = a.start.Add(a.end.Sub(a.start).Truncate(time.Second))
	}
	_, err = tx.Exec(ctx, `UPDATE app_allocations SET billing_price_id=$2, billed_until=$3 WHERE allocation_id=$1`, a.id, a.priceID, a.start)
	return err
}

// ComputeChargeMicros is floor(gpus × milliseconds × price per GPU-hour / 3,600,000), exact.
func ComputeChargeMicros(gpus int64, d time.Duration, microsPerGPUHour int64) int64 {
	if gpus <= 0 || d <= 0 || microsPerGPUHour <= 0 {
		return 0
	}
	v := new(big.Int).Mul(big.NewInt(gpus), big.NewInt(d.Milliseconds()))
	v.Mul(v, big.NewInt(microsPerGPUHour))
	v.Quo(v, big.NewInt(3_600_000))
	if !v.IsInt64() {
		return MaxCreditMicros
	}
	return v.Int64()
}

// chargeInterval writes one compute entry for [start, end) and debits the balance once.
func chargeInterval(ctx context.Context, tx pgx.Tx, org string, a meteredAllocation) (bool, int64, error) {
	d := a.end.Sub(a.start)
	if d < time.Second {
		if !a.live {
			// Released with less than a second left: close it so it is not revisited.
			_, err := tx.Exec(ctx, `UPDATE app_allocations SET billed_until=$2 WHERE allocation_id=$1`, a.id, a.end)
			return false, 0, err
		}
		return false, 0, nil
	}
	amount := ComputeChargeMicros(a.gpus, d, a.priceMicros)
	ref := fmt.Sprintf("compute:%s:%d", a.id, a.end.UnixMilli())
	tag, err := tx.Exec(ctx, `
INSERT INTO app_org_credit_entries (org_id, kind, status, ref, app, allocation_id, gpu_ms, price_id, amount_micros)
VALUES ($1,'compute','charged',$2,$3,$4,$5,$6,$7) ON CONFLICT (org_id, ref) WHERE ref <> '' DO NOTHING`,
		org, ref, a.app, a.id, a.gpus*d.Milliseconds(), a.priceID, amount)
	if err != nil {
		return false, 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_allocations SET billed_until=$2 WHERE allocation_id=$1`, a.id, a.end); err != nil {
		return false, 0, err
	}
	if tag.RowsAffected() == 0 {
		return false, 0, nil
	}
	_, err = tx.Exec(ctx, `
UPDATE app_org_credit_accounts SET balance_micros=balance_micros-$2, updated_at=clock_timestamp() WHERE org_id=$1`, org, amount)
	return err == nil, amount, err
}

// applyCreditState warns, starts the grace period, or suspends, from the balance after charging.
func applyCreditState(ctx context.Context, tx pgx.Tx, org string, now time.Time, burnPerHour int64, apps map[string]bool, report *ComputeMeterReport) error {
	account, err := readCreditAccount(ctx, tx, org)
	if err != nil {
		return err
	}
	var limit int64
	var warned, grace *time.Time
	if err := tx.QueryRow(ctx, `
SELECT credit_limit_micros, compute_low_warned_at, compute_grace_started_at FROM app_org_credit_accounts WHERE org_id=$1`, org).
		Scan(&limit, &warned, &grace); err != nil {
		return err
	}
	available := account.BalanceMicros - account.OwedMicros - account.HeldMicros + limit
	exhausted := available <= 0 || (account.MonthlyLimitMicros != nil && account.MonthSpentMicros >= *account.MonthlyLimitMicros)
	if !exhausted {
		low := burnPerHour > 0 && ComputeChargeMicros(1, computeLowRunway, burnPerHour) > available
		switch {
		case low && warned == nil:
			report.Warned++
			if _, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET compute_low_warned_at=$2, compute_grace_started_at=NULL WHERE org_id=$1`, org, now); err != nil {
				return err
			}
			return billingEvent(ctx, tx, org, computeLowKind, map[string]any{"available_micros": available, "burn_micros_per_hour": burnPerHour})
		case !low:
			_, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET compute_low_warned_at=NULL, compute_grace_started_at=NULL, compute_suspended_at=NULL WHERE org_id=$1`, org)
			return err
		default:
			_, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET compute_grace_started_at=NULL WHERE org_id=$1`, org)
			return err
		}
	}
	if len(apps) == 0 {
		// Nothing billed is running, so nothing more can be owed. Clear the warning and grace
		// state, so an app started later while credit is still short gets its own full grace.
		_, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET compute_low_warned_at=NULL, compute_grace_started_at=NULL WHERE org_id=$1`, org)
		return err
	}
	if grace == nil {
		report.GraceStarted++
		if _, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET compute_grace_started_at=$2, compute_low_warned_at=COALESCE(compute_low_warned_at,$2) WHERE org_id=$1`, org, now); err != nil {
			return err
		}
		return billingEvent(ctx, tx, org, computeGraceKind, map[string]any{
			"available_micros": available, "suspend_at": now.Add(ComputeGrace).UTC().Format(time.RFC3339)})
	}
	if now.Sub(*grace) < ComputeGrace {
		return nil
	}
	return suspendBilledApps(ctx, tx, org, now, apps, report)
}

// suspendBilledApps suspends the apps still running billed GPU time; the controller then
// releases their GPUs (the same path as any suspended app).
func suspendBilledApps(ctx context.Context, tx pgx.Tx, org string, now time.Time, apps map[string]bool, report *ComputeMeterReport) error {
	names := make([]string, 0, len(apps))
	for app := range apps {
		names = append(names, app)
	}
	rows, err := tx.Query(ctx, `
UPDATE app_org_revision_state SET admission_mode='suspended'
WHERE org_id=$1 AND app = ANY($2) AND admission_mode<>'suspended' RETURNING app`, org, names)
	if err != nil {
		return err
	}
	suspended, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(suspended) == 0 {
		return nil
	}
	report.Suspended += len(suspended)
	if _, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET compute_suspended_at=$2 WHERE org_id=$1`, org, now); err != nil {
		return err
	}
	meter := orgActor{kind: "system", id: "billing"}
	for _, app := range suspended {
		if err := auditOrg(ctx, tx, org, meter, "app.suspend", app+" ("+ComputeSuspendReason+")"); err != nil {
			return err
		}
	}
	return billingEvent(ctx, tx, org, computeSuspendedKind, map[string]any{"apps": suspended, "reason": ComputeSuspendReason})
}

func billingEvent(ctx context.Context, tx pgx.Tx, org, kind string, fields map[string]any) error {
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, app, subject, fields) VALUES ($1,$2,'',$2,$3)`, kind, org, body)
	return err
}
