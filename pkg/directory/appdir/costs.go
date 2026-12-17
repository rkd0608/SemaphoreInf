package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cost attribution (ADR-108, P22-A5). The allocation ledger, the frozen reservation price and
// settled session usage are the only inputs: a worker's billed interval is priced at the
// hourly cost recorded with its intent, and each wall-clock minute is split equally among the
// settled sessions overlapping it. A minute with no session is idle warm cost. By construction
// session cost plus idle cost equals billed cost for every row.

const (
	maxCostWindow  = 31 * 24 * time.Hour
	costGroupsMax  = 200
	costReadTimout = 5 * time.Second
	// costAlertKind is the outbox event a crossing budget writes.
	costAlertKind = "cost.budget"
)

var (
	ErrCostWindowInvalid = errors.New("appdir: cost requires a known window of at most 31 days")
	ErrCostBudgetInvalid = errors.New("appdir: a budget needs a positive limit and an alert percentage from 1 to 100")
	// ErrWindowInvalid is an unknown preset for a windowed console read.
	ErrWindowInvalid = errors.New("appdir: unknown console window")
)

// costWindows are the fixed presets the console and CLI share with the usage report.
var costWindows = map[string]time.Duration{
	"1h":  time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// CostWindow reports a preset's duration.
func CostWindow(name string) (time.Duration, bool) {
	d, ok := costWindows[name]
	return d, ok
}

// ConsoleWindow reports one fixed preset shared by the console's windowed reads.
func ConsoleWindow(name string) (time.Duration, bool) { return CostWindow(name) }

// CostTotals is one scope's attributed cost in integer micro-units of the operator's currency.
type CostTotals struct {
	Workers        int     `json:"workers"`
	Unpriced       int     `json:"unpriced,omitempty"`
	WorkerSeconds  float64 `json:"worker_seconds"`
	GPUSeconds     float64 `json:"gpu_seconds"`
	BilledMicros   int64   `json:"billed_micros"`
	SessionMicros  int64   `json:"session_micros"`
	IdleMicros     int64   `json:"idle_micros"`
	SessionMinutes float64 `json:"session_minutes"`
	// RevenueMicros is GPU time charged to the customer in the window (Plan 39 B8), so
	// revenue minus billed cost is the margin per app and revision.
	RevenueMicros int64 `json:"revenue_micros,omitempty"`
	// MicrosPerSessionMinute is all-in cost (idle included) per settled session minute.
	MicrosPerSessionMinute *float64 `json:"micros_per_session_minute,omitempty"`
	// SessionMicrosPerMinute is the serving cost alone per settled session minute.
	SessionMicrosPerMinute *float64 `json:"session_micros_per_minute,omitempty"`
}

// CostGroup is cost by app and revision; revision is empty when the ledger has none.
type CostGroup struct {
	App      string `json:"app"`
	Revision string `json:"revision,omitempty"`
	CostTotals
}

// CostBudget is one organization or app's monthly spend limit and how much of it is used.
type CostBudget struct {
	App            string     `json:"app,omitempty"`
	Period         string     `json:"period"`
	LimitMicros    int64      `json:"limit_micros"`
	AlertPercent   int        `json:"alert_percent"`
	SpentMicros    int64      `json:"spent_micros"`
	Percent        float64    `json:"percent"`
	AlertedPercent int        `json:"alerted_percent,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
}

// ConsoleCost is the Usage and cost page's read.
type ConsoleCost struct {
	From   time.Time   `json:"from"`
	To     time.Time   `json:"to"`
	Window string      `json:"window"`
	App    string      `json:"app,omitempty"`
	Totals CostTotals  `json:"totals"`
	Groups []CostGroup `json:"groups"`
	Budget *CostBudget `json:"budget,omitempty"`
}

// costQuerier is satisfied by the pool and by a transaction.
type costQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type costAllocation struct {
	id, app, revision, profile, placement string
	start, end                            time.Time
	priceMicros                           int64
	gpuCount                              int
}

type costUsage struct {
	allocation string
	start, end time.Time
	minutes    float64
}

// costAttribution prices every allocation that overlapped [from, to) and splits its cost by
// minute. It does not authorize; callers pass an authorized scope or the internal budget pass.
func costAttribution(ctx context.Context, q costQuerier, org, app string, from, to time.Time) (CostTotals, []CostGroup, error) {
	var now time.Time
	if err := q.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return CostTotals{}, nil, err
	}
	rows, err := q.Query(ctx, `
SELECT allocation_id, app, COALESCE(org_revision_id,''), profile_id, placement, created_at,
       state, updated_at, reservation
FROM app_allocations
WHERE org_id=$1 AND ($2='' OR (app=$2 AND created_at>=`+incarnationStart("$1", "$2")+`)) AND created_at < $4
  AND (CASE WHEN state IN ('terminated','absent','failed') THEN updated_at ELSE $5::timestamptz END) > $3
ORDER BY created_at, allocation_id`, org, app, from, to, now)
	if err != nil {
		return CostTotals{}, nil, err
	}
	allocs := []costAllocation{}
	index := map[string]int{}
	for rows.Next() {
		var a costAllocation
		var state string
		var created, updated time.Time
		var reservation []byte
		if err := rows.Scan(&a.id, &a.app, &a.revision, &a.profile, &a.placement, &created, &state, &updated, &reservation); err != nil {
			rows.Close()
			return CostTotals{}, nil, err
		}
		a.start = created
		if state == "terminated" || state == "absent" || state == "failed" {
			a.end = updated
		} else {
			a.end = now
		}
		if !a.end.After(a.start) {
			continue
		}
		var units reservationUnits
		if len(reservation) > 0 {
			if err := json.Unmarshal(reservation, &units); err != nil {
				return CostTotals{}, nil, fmt.Errorf("allocation %s reservation: %w", a.id, err)
			}
		}
		a.priceMicros, a.gpuCount = units.HourlyCostMicros, units.GPUCount
		index[a.id] = len(allocs)
		allocs = append(allocs, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CostTotals{}, nil, err
	}
	usage := make([][]costUsage, len(allocs))
	rows, err = q.Query(ctx, `
SELECT s.allocation_id, u.started_at, u.ended_at, u.session_minutes
FROM app_usage u JOIN app_sessions s ON s.session_id=u.session_id
WHERE s.tenant_id=$1 AND s.allocation_id IS NOT NULL AND ($2='' OR s.app=$2)
  AND u.ended_at > $3 AND u.started_at < $4`, org, app, from, to)
	if err != nil {
		return CostTotals{}, nil, err
	}
	for rows.Next() {
		var u costUsage
		if err := rows.Scan(&u.allocation, &u.start, &u.end, &u.minutes); err != nil {
			rows.Close()
			return CostTotals{}, nil, err
		}
		if i, ok := index[u.allocation]; ok && u.end.After(u.start) {
			usage[i] = append(usage[i], u)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CostTotals{}, nil, err
	}

	var totals CostTotals
	groups := map[string]*CostGroup{}
	for i, a := range allocs {
		day := attributeAllocation(a, usage[i], from, to)
		addTotals(&totals, day)
		key := a.app + "\x00" + a.revision
		g := groups[key]
		if g == nil {
			g = &CostGroup{App: a.app, Revision: a.revision}
			groups[key] = g
		}
		addTotals(&g.CostTotals, day)
	}
	if err := addRevenue(ctx, q, org, app, from, to, groups, &totals); err != nil {
		return CostTotals{}, nil, err
	}
	out := make([]CostGroup, 0, len(groups))
	for _, g := range groups {
		rate(&g.CostTotals)
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BilledMicros != out[j].BilledMicros {
			return out[i].BilledMicros > out[j].BilledMicros
		}
		if out[i].App != out[j].App {
			return out[i].App < out[j].App
		}
		return out[i].Revision < out[j].Revision
	})
	if len(out) > costGroupsMax {
		out = out[:costGroupsMax]
	}
	rate(&totals)
	return totals, out, nil
}

// addRevenue adds compute charges written in [from, to) to their app and revision groups. A
// schema without compute billing (migration 0107) has no revenue.
func addRevenue(ctx context.Context, q costQuerier, org, app string, from, to time.Time, groups map[string]*CostGroup, totals *CostTotals) error {
	var ready bool
	if err := q.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema=current_schema() AND table_name='app_org_credit_entries' AND column_name='allocation_id')`).Scan(&ready); err != nil || !ready {
		return err
	}
	rows, err := q.Query(ctx, `
SELECT e.app, COALESCE(a.org_revision_id,''), sum(e.amount_micros)::bigint
FROM app_org_credit_entries e LEFT JOIN app_allocations a ON a.allocation_id=e.allocation_id
WHERE e.org_id=$1 AND e.kind='compute' AND ($2='' OR e.app=$2) AND e.created_at>=$3 AND e.created_at<$4
GROUP BY 1, 2`, org, app, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var g CostGroup
		if err := rows.Scan(&g.App, &g.Revision, &g.RevenueMicros); err != nil {
			return err
		}
		key := g.App + "\x00" + g.Revision
		if have := groups[key]; have != nil {
			have.RevenueMicros += g.RevenueMicros
		} else {
			groups[key] = &g
		}
		totals.RevenueMicros += g.RevenueMicros
	}
	return rows.Err()
}

// attributeAllocation prices one worker's clipped interval and splits it minute by minute.
func attributeAllocation(a costAllocation, usage []costUsage, from, to time.Time) CostTotals {
	start, end := a.start, a.end
	if start.Before(from) {
		start = from
	}
	if end.After(to) {
		end = to
	}
	var day CostTotals
	day.Workers = 1
	if !end.After(start) {
		return day
	}
	seconds := end.Sub(start).Seconds()
	day.WorkerSeconds = seconds
	day.GPUSeconds = seconds * float64(a.gpuCount)
	if a.priceMicros <= 0 {
		day.Unpriced = 1
		return day
	}
	billed := int64(float64(a.priceMicros) * seconds / 3600)
	day.BilledMicros = billed
	if billed <= 0 {
		return day
	}
	// Walk the interval in minute buckets. Every bucket belongs entirely to the sessions that
	// overlap it, split equally, or to idle warm cost.
	type bucket struct {
		from, to time.Time
		cost     int64
		active   int
	}
	buckets := make([]bucket, 0, int(seconds/60)+1)
	var assigned int64
	for b := start; b.Before(end); {
		e := b.Add(time.Minute)
		if e.After(end) {
			e = end
		}
		cost := int64(float64(a.priceMicros) * e.Sub(b).Seconds() / 3600)
		active := 0
		for _, u := range usage {
			if u.start.Before(e) && u.end.After(b) {
				active++
			}
		}
		buckets = append(buckets, bucket{from: b, to: e, cost: cost, active: active})
		assigned += cost
		b = e
	}
	// Flooring per bucket can leave a few micros unassigned; the last minute carries them so
	// the buckets always sum to the interval's exact floor.
	if len(buckets) > 0 && billed > assigned {
		buckets[len(buckets)-1].cost += billed - assigned
	}
	for _, b := range buckets {
		if b.active == 0 {
			day.IdleMicros += b.cost
			continue
		}
		day.SessionMicros += b.cost
	}
	// Session minutes count the part of each settled session inside both the worker's billed
	// interval and the read window.
	for _, u := range usage {
		lo, hi := maxTime(u.start, start), minTime(u.end, end)
		if !hi.After(lo) {
			continue
		}
		day.SessionMinutes += u.minutes * hi.Sub(lo).Seconds() / u.end.Sub(u.start).Seconds()
	}
	return day
}

func addTotals(dst *CostTotals, add CostTotals) {
	dst.Workers += add.Workers
	dst.Unpriced += add.Unpriced
	dst.WorkerSeconds += add.WorkerSeconds
	dst.GPUSeconds += add.GPUSeconds
	dst.BilledMicros += add.BilledMicros
	dst.SessionMicros += add.SessionMicros
	dst.IdleMicros += add.IdleMicros
	dst.SessionMinutes += add.SessionMinutes
}

func rate(t *CostTotals) {
	t.MicrosPerSessionMinute = nil
	t.SessionMicrosPerMinute = nil
	if t.SessionMinutes <= 0 {
		return
	}
	allIn := float64(t.BilledMicros) / t.SessionMinutes
	serving := float64(t.SessionMicros) / t.SessionMinutes
	t.MicrosPerSessionMinute = &allIn
	t.SessionMicrosPerMinute = &serving
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// ConsoleCosts returns the attributed cost for one organization and window (ADR-108).
func (s *Store) ConsoleCosts(ctx context.Context, token, org, app, window string) (ConsoleCost, error) {
	preset, ok := CostWindow(window)
	if !ok {
		return ConsoleCost{}, ErrCostWindowInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, costReadTimout)
	defer cancel()
	var out ConsoleCost
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		from := now.Add(-preset).UTC().Truncate(time.Microsecond)
		to := now.UTC().Truncate(time.Microsecond)
		out.From, out.To, out.Window, out.App = from, to, window, scoped
		out.Totals, out.Groups, err = costAttribution(ctx, tx, org, scoped, from, to)
		if err != nil {
			return err
		}
		out.Budget, err = readCostBudget(ctx, tx, org, scoped, now)
		return err
	})
	if err != nil {
		return ConsoleCost{}, err
	}
	if out.Groups == nil {
		out.Groups = []CostGroup{}
	}
	return out, nil
}

// ConsoleCostBudget returns one budget and its current period spend. A missing budget reads as
// a zero limit, so the console can offer to set one.
func (s *Store) ConsoleCostBudget(ctx context.Context, token, org, app string) (CostBudget, error) {
	ctx, cancel := context.WithTimeout(ctx, costReadTimout)
	defer cancel()
	var out CostBudget
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		b, err := readCostBudget(ctx, tx, org, scoped, now)
		if b != nil {
			out = *b
		}
		return err
	})
	return out, err
}

func readCostBudget(ctx context.Context, tx pgx.Tx, org, app string, now time.Time) (*CostBudget, error) {
	period := now.UTC().Format("2006-01")
	month := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	totals, _, err := costAttribution(ctx, tx, org, app, month, now)
	if err != nil {
		return nil, err
	}
	out := CostBudget{App: app, Period: period, SpentMicros: totals.BilledMicros}
	var updated *time.Time
	err = tx.QueryRow(ctx, `
SELECT limit_micros, alert_percent, alerted_percent, updated_at
FROM app_org_cost_budgets WHERE org_id=$1 AND app=$2`, org, app).
		Scan(&out.LimitMicros, &out.AlertPercent, &out.AlertedPercent, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return &out, nil
	}
	if err != nil {
		return nil, err
	}
	out.UpdatedAt = updated
	if out.LimitMicros > 0 {
		out.Percent = float64(out.SpentMicros) * 100 / float64(out.LimitMicros)
	}
	return &out, nil
}

// SetConsoleCostBudget writes one budget. A zero limit removes it. Owners and admins only.
func (s *Store) SetConsoleCostBudget(ctx context.Context, token, org, app string, limit int64, alertPercent int) (CostBudget, error) {
	if limit <= 0 || alertPercent < 1 || alertPercent > 100 {
		return CostBudget{}, ErrCostBudgetInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, costReadTimout)
	defer cancel()
	var out CostBudget
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		if actor.kind == "human" && actor.role != "owner" && actor.role != "admin" {
			return ErrForbidden
		}
		if scoped != "" {
			if err := requireOrgApp(ctx, tx, org, scoped); err != nil {
				return err
			}
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO app_org_cost_budgets (org_id, app, limit_micros, alert_percent, alerted_period, alerted_percent, updated_at)
VALUES ($1,$2,$3,$4,'',0,clock_timestamp())
ON CONFLICT (org_id, app) DO UPDATE
SET limit_micros=EXCLUDED.limit_micros, alert_percent=EXCLUDED.alert_percent,
    alerted_period=CASE WHEN app_org_cost_budgets.limit_micros=EXCLUDED.limit_micros
                         AND app_org_cost_budgets.alert_percent=EXCLUDED.alert_percent
                        THEN app_org_cost_budgets.alerted_period ELSE '' END,
    alerted_percent=CASE WHEN app_org_cost_budgets.limit_micros=EXCLUDED.limit_micros
                           AND app_org_cost_budgets.alert_percent=EXCLUDED.alert_percent
                         THEN app_org_cost_budgets.alerted_percent ELSE 0 END,
    updated_at=clock_timestamp()`, org, scoped, limit, alertPercent)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		b, err := readCostBudget(ctx, tx, org, scoped, now)
		if b != nil {
			out = *b
		}
		return err
	})
	return out, err
}

// CheckCostBudgets compares every budget's current month spend and writes at most one
// cost.budget event per period and level. It is idempotent across controllers and restarts.
func (s *Store) CheckCostBudgets(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT org_id, app FROM app_org_cost_budgets`)
	if err != nil {
		return 0, err
	}
	type budgetKey struct{ org, app string }
	keys := []budgetKey{}
	for rows.Next() {
		var k budgetKey
		if err := rows.Scan(&k.org, &k.app); err != nil {
			rows.Close()
			return 0, err
		}
		keys = append(keys, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	alerted := 0
	for _, k := range keys {
		did, err := s.checkCostBudget(ctx, k.org, k.app)
		if err != nil {
			return alerted, err
		}
		if did {
			alerted++
		}
	}
	return alerted, nil
}

func (s *Store) checkCostBudget(ctx context.Context, org, app string) (bool, error) {
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return false, err
	}
	var limit int64
	var alertPercent, alertedPercent int
	var alertedPeriod, period string
	err := s.pool.QueryRow(ctx, `
SELECT limit_micros, alert_percent, alerted_period, alerted_percent FROM app_org_cost_budgets
WHERE org_id=$1 AND app=$2`, org, app).Scan(&limit, &alertPercent, &alertedPeriod, &alertedPercent)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	period = now.UTC().Format("2006-01")
	month := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	totals, _, err := costAttribution(ctx, s.pool, org, app, month, now)
	if err != nil {
		return false, err
	}
	spent := totals.BilledMicros
	level := 0
	if limit > 0 {
		if spent >= limit {
			level = 100
		} else if spent*100 >= limit*int64(alertPercent) {
			level = alertPercent
		}
	}
	if level == 0 || (alertedPeriod == period && alertedPercent >= level) {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Claim the level atomically; a concurrent controller that lost the race writes no event.
	tag, err := tx.Exec(ctx, `
UPDATE app_org_cost_budgets SET alerted_period=$3, alerted_percent=$4, updated_at=clock_timestamp()
WHERE org_id=$1 AND app=$2 AND (alerted_period<>$3 OR alerted_percent<$4)`,
		org, app, period, level)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	fields, err := json.Marshal(map[string]any{
		"period": period, "limit_micros": limit, "spent_micros": spent, "level": level,
	})
	if err != nil {
		return false, err
	}
	subject := org
	if app != "" {
		subject = app
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_events (kind, tenant_id, app, subject, fields) VALUES ($1,$2,$3,$4,$5)`,
		costAlertKind, org, app, subject, fields); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
