package appdir

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// Cost attribution (ADR-108): the minute split and the billed-time arithmetic are pure and are
// tested without a database; scoping, budgets and alert idempotency use the real PostgreSQL.
func TestCostAttributionSplitsMinutesBetweenSessions(t *testing.T) {
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	// $3.60/hour = 1,000 micro-units a second = 60,000 a minute.
	const price = 3_600_000
	a := costAllocation{start: start, end: start.Add(time.Hour), priceMicros: price, gpuCount: 1}
	// Ten settled minutes inside the hour.
	usage := []costUsage{{start: start.Add(10 * time.Minute), end: start.Add(20 * time.Minute), minutes: 10}}
	day := attributeAllocation(a, usage, start, start.Add(time.Hour))
	if day.BilledMicros != price || day.WorkerSeconds != 3600 || day.GPUSeconds != 3600 {
		t.Fatalf("billed %+v", day)
	}
	if day.SessionMicros != 10*60_000 || day.IdleMicros != 50*60_000 {
		t.Fatalf("split %+v", day)
	}
	if day.SessionMicros+day.IdleMicros != day.BilledMicros {
		t.Fatalf("cost does not add up: %+v", day)
	}
	if day.SessionMinutes != 10 {
		t.Fatalf("session minutes %v", day.SessionMinutes)
	}
}

// Plan 38 M1: an N-GPU replica bills its allocation price once and reports N GPU-seconds a second.
func TestCostAttributionCountsEveryGPUOfTheSet(t *testing.T) {
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	a := costAllocation{start: start, end: start.Add(time.Hour), priceMicros: 8 * 3_600_000, gpuCount: 8}
	day := attributeAllocation(a, nil, start, start.Add(time.Hour))
	if day.BilledMicros != 8*3_600_000 || day.WorkerSeconds != 3600 || day.GPUSeconds != 8*3600 {
		t.Fatalf("eight-GPU hour %+v", day)
	}
}

func TestCostAttributionDividesConcurrentMinutes(t *testing.T) {
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	a := costAllocation{start: start, end: start.Add(time.Minute), priceMicros: 3_600_000}
	usage := []costUsage{
		{start: start, end: start.Add(time.Minute), minutes: 1},
		{start: start, end: start.Add(time.Minute), minutes: 1},
	}
	day := attributeAllocation(a, usage, start, start.Add(time.Minute))
	if day.BilledMicros != 60_000 || day.SessionMicros != 60_000 || day.IdleMicros != 0 {
		t.Fatalf("concurrent split %+v", day)
	}
	if day.SessionMinutes != 2 {
		t.Fatalf("minutes %v", day.SessionMinutes)
	}
	rate(&day)
	if day.MicrosPerSessionMinute == nil || *day.MicrosPerSessionMinute != 30_000 {
		t.Fatalf("all-in rate %v", day.MicrosPerSessionMinute)
	}
}

func TestCostAttributionClipsToTheWindowAndCountsUnpriced(t *testing.T) {
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	a := costAllocation{start: start, end: start.Add(time.Hour), priceMicros: 3_600_000}
	// The read window sees only the first fifteen minutes.
	day := attributeAllocation(a, nil, start, start.Add(15*time.Minute))
	if day.BilledMicros != 15*60_000 || day.IdleMicros != day.BilledMicros || day.SessionMicros != 0 {
		t.Fatalf("clipped %+v", day)
	}
	free := attributeAllocation(costAllocation{start: start, end: start.Add(time.Hour)}, nil, start, start.Add(time.Hour))
	if free.Unpriced != 1 || free.BilledMicros != 0 || free.WorkerSeconds != 3600 {
		t.Fatalf("unpriced %+v", free)
	}
}

// costFixture: one organization with two workers, an hour of billed time and ten settled
// minutes, written directly so the ledger is exact.
type costFixture struct {
	*Store
	ctx   context.Context
	org   string
	owner string
	app   string
}

func newCostFixture(t *testing.T, ctx context.Context) *costFixture {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	const migrations = "../../../infra/migrations/"
	if err := s.Migrate(ctx, migrations+"0027_app_artifact_preparation.sql", migrations+"0103_artifact_preparation_attempts.sql", migrations+"0104_allocation_weight_progress.sql", migrations+"0028_app_worker_enrollment.sql",
		migrations+"0031_allocation_intent.sql", migrations+"0032_allocation_children.sql",
		migrations+"0035_replica_timeline.sql", migrations+"0036_allocation_timeline.sql",
		migrations+"0065_cost_attribution.sql"); err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	owner, _, err := s.IssueLocalIdentity(ctx, "cost-owner-"+suffix, "cost-owner-"+suffix+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "cost-org-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	f := &costFixture{Store: s, ctx: ctx, org: org.ID, owner: owner, app: "voice-" + suffix}
	f.deployRevision(t)
	return f
}

// deployRevision gives the organization its app so an app-scoped budget is valid.
func (f *costFixture) deployRevision(t *testing.T) {
	t.Helper()
	f.exec(t, `INSERT INTO app_tenants (tenant_id) VALUES ($1) ON CONFLICT DO NOTHING`, f.org)
	f.exec(t, `
INSERT INTO app_registry (app, tenant_id, spec, spec_sha256, version, state)
VALUES ($1,$2,'{}'::jsonb,'spec-a',1,'active')`, f.app, f.org)
	f.exec(t, `
INSERT INTO app_org_revisions (revision_id, org_id, app, spec, spec_sha256, secret_versions)
VALUES ('rev_cost_1',$1,$2,'{}'::jsonb,'spec-a','{}')`, f.org, f.app)
	f.exec(t, `
INSERT INTO app_org_revision_state (org_id, app, active_revision_id, desired_revision_id)
VALUES ($1,$2,'rev_cost_1','rev_cost_1')`, f.org, f.app)
}

func (f *costFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(f.ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// worker inserts one terminal allocation and returns its exact created and updated times.
func (f *costFixture) worker(t *testing.T, id string, createdAgo, billedFor time.Duration, price int64) (time.Time, time.Time) {
	t.Helper()
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, org_revision_id, profile_id, placement, reservation)
VALUES ($1,'local',$2,'spec-a','terminated','ctl',1,
  clock_timestamp()-make_interval(secs=>$3::float8),
  clock_timestamp()-make_interval(secs=>$4::float8),
  $5,'rev_cost_1','local-l4','local',$6)`,
		id, f.app, createdAgo.Seconds(), (createdAgo - billedFor).Seconds(), f.org,
		`{"instances":1,"gpu_count":1,"gpu_type":"L4","hourly_cost_micros":`+strconv.FormatInt(price, 10)+`}`)
	var created, updated time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT created_at, updated_at FROM app_allocations WHERE allocation_id=$1`, id).
		Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	return created, updated
}

// session inserts a settled session on an allocation and its exactly-once usage row.
func (f *costFixture) session(t *testing.T, id, allocation string, start, end time.Time) {
	t.Helper()
	agent, gateway := "agent-"+id, "gateway-"+id
	for _, m := range []struct{ id, kind string }{{agent, "agent"}, {gateway, "gateway"}} {
		f.exec(t, `
INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ($1,$2,1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`, m.id, m.kind)
	}
	f.exec(t, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, held,
  generation, restart_after_session, state)
VALUES ($1,$2,'spec-a',$3,1,'http://127.0.0.1:9/echo',1,1,1,false,'ready')`, "replica-"+id, f.app, agent)
	f.exec(t, `
INSERT INTO app_sessions (session_id, tenant_id, app, replica_id, generation, gateway_id, gateway_epoch,
  state, admitted_at, started_at, ended_at, end_reason, allocation_id)
VALUES ($1,$2,$3,$4,1,$5,1,'ended',$6,$6,$7,'closed',$8)`,
		id, f.org, f.app, "replica-"+id, gateway, start, end, allocation)
	f.exec(t, `INSERT INTO app_usage (session_id, tenant_id, app, replica_id, started_at, ended_at, session_minutes, reason)
VALUES ($1,$2,$3,$4,$5,$6,$7,'closed')`,
		id, f.org, f.app, "replica-"+id, start, end, end.Sub(start).Minutes())
}

func minutesNear(got, want float64) bool {
	d := got - want
	return d < 1e-6 && d > -1e-6
}

func TestPgConsoleCostsAddUpAndStayInOneOrganization(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	// An hour at $3.60, ten minutes served, and a second unpriced worker still accruing.
	created, _ := f.worker(t, "alloc-cost-1", 2*time.Hour, time.Hour, 3_600_000)
	f.session(t, "ses_cost_1", "alloc-cost-1", created.Add(10*time.Minute), created.Add(20*time.Minute))
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, org_revision_id, profile_id, placement, reservation)
VALUES ('alloc-cost-2','local',$1,'spec-a','running','ctl',1,
  clock_timestamp()-interval '5 minutes', clock_timestamp(), $2,'rev_cost_1','local-l4','local','')`, f.app, f.org)

	got, err := f.ConsoleCosts(ctx, f.owner, f.org, "", "24h")
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.Workers != 2 || got.Totals.Unpriced != 1 {
		t.Fatalf("totals %+v", got.Totals)
	}
	if got.Totals.BilledMicros != 3_600_000 {
		t.Fatalf("billed %d", got.Totals.BilledMicros)
	}
	if got.Totals.SessionMicros != 10*60_000 || got.Totals.IdleMicros != 50*60_000 {
		t.Fatalf("split %+v", got.Totals)
	}
	if got.Totals.SessionMicros+got.Totals.IdleMicros != got.Totals.BilledMicros {
		t.Fatalf("cost does not add up: %+v", got.Totals)
	}
	if !minutesNear(got.Totals.SessionMinutes, 10) {
		t.Fatalf("minutes %v", got.Totals.SessionMinutes)
	}
	if len(got.Groups) != 1 || got.Groups[0].App != f.app || got.Groups[0].BilledMicros != 3_600_000 {
		t.Fatalf("groups %+v", got.Groups)
	}

	// A second organization's owner cannot read this one.
	otherOwner, _, err := f.IssueLocalIdentity(ctx, "cost-other-"+strconv.FormatInt(time.Now().UnixNano(), 36), "cost-other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.ConsoleCosts(ctx, otherOwner, f.org, "", "24h"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign read: %v", err)
	}
	if _, err := f.ConsoleCosts(ctx, f.owner, f.org, "", "2h"); !errors.Is(err, ErrCostWindowInvalid) {
		t.Fatalf("bad window: %v", err)
	}
}

func TestPgCostBudgetAlertsOncePerLevelAndPeriod(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	created, _ := f.worker(t, "alloc-budget-1", 2*time.Hour, time.Hour, 3_600_000)
	f.session(t, "ses_budget_1", "alloc-budget-1", created.Add(10*time.Minute), created.Add(20*time.Minute))

	budget, err := f.SetConsoleCostBudget(ctx, f.owner, f.org, "", 4_500_000, 80)
	if err != nil {
		t.Fatal(err)
	}
	if budget.LimitMicros != 4_500_000 || budget.SpentMicros != 3_600_000 {
		t.Fatalf("budget %+v", budget)
	}
	if budget.Percent < 79.9 || budget.Percent > 80.1 {
		t.Fatalf("percent %v", budget.Percent)
	}
	// 80% of 4.5M is 3.6M: this crosses the alert exactly.
	n, err := f.CheckCostBudgets(ctx)
	if err != nil || n != 1 {
		t.Fatalf("first pass %d %v", n, err)
	}
	if events := budgetEvents(t, f.Store, f.org); events != 1 {
		t.Fatalf("events %d", events)
	}
	// A restart or another controller must not repeat it.
	if n, err := f.CheckCostBudgets(ctx); err != nil || n != 0 {
		t.Fatalf("second pass %d %v", n, err)
	}
	if events := budgetEvents(t, f.Store, f.org); events != 1 {
		t.Fatalf("repeated alert: %d", events)
	}
	// Lowering the budget below the spend alerts at the limit level.
	if _, err := f.SetConsoleCostBudget(ctx, f.owner, f.org, "", 1_000_000, 80); err != nil {
		t.Fatal(err)
	}
	if n, err := f.CheckCostBudgets(ctx); err != nil || n != 1 {
		t.Fatalf("limit pass %d %v", n, err)
	}
	// A viewer member cannot set a budget.
	viewerSubject := "cost-viewer-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	viewer, _, err := f.IssueLocalIdentity(ctx, viewerSubject, "cost-viewer@example.test")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO app_org_members (org_id, subject, role) VALUES ($1,$2,'viewer')`, f.org, viewerSubject)
	if _, err := f.SetConsoleCostBudget(ctx, viewer, f.org, "", 2_000_000, 80); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer budget write: %v", err)
	}
	// Invalid budgets are refused.
	if _, err := f.SetConsoleCostBudget(ctx, f.owner, f.org, "", 0, 80); !errors.Is(err, ErrCostBudgetInvalid) {
		t.Fatalf("zero limit: %v", err)
	}
	if _, err := f.SetConsoleCostBudget(ctx, f.owner, f.org, "missing", 1_000_000, 80); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing app: %v", err)
	}
}

func budgetEvents(t *testing.T, s *Store, org string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM app_events WHERE tenant_id=$1 AND kind=$2`, org, costAlertKind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
