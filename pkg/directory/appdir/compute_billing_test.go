package appdir

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Plan 39 B8: GPU-second charging. The arithmetic is pure; the meter, the ledger, the grace
// period and suspension run against the real PostgreSQL.

func TestComputeChargeMicros(t *testing.T) {
	const threeDollars = 3_000_000
	cases := []struct {
		name  string
		gpus  int64
		d     time.Duration
		price int64
		want  int64
	}{
		{"design example 2 GPUs 90.5 s at $3", 2, 90500 * time.Millisecond, threeDollars, 150833},
		{"one GPU one hour", 1, time.Hour, threeDollars, threeDollars},
		{"eight GPUs one second", 8, time.Second, threeDollars, 6666},
		{"rounds down", 1, time.Millisecond, 1, 0},
		{"no GPUs", 0, time.Hour, threeDollars, 0},
		{"no time", 1, 0, threeDollars, 0},
		{"overflow caps", 1 << 40, 1 << 62, 1 << 40, MaxCreditMicros},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ComputeChargeMicros(c.gpus, c.d, c.price); got != c.want {
				t.Fatalf("ComputeChargeMicros(%d, %v, %d) = %d, want %d", c.gpus, c.d, c.price, got, c.want)
			}
		})
	}
}

type computeFixture struct {
	*costFixture
	price string
}

const computeGPUType = "H100"

func newComputeFixture(t *testing.T) *computeFixture {
	t.Helper()
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	const migrations = "../../../infra/migrations/"
	if err := f.Migrate(ctx, migrations+"0096_model_api_credit.sql", migrations+"0107_compute_billing.sql"); err != nil {
		t.Fatal(err)
	}
	// $3 per GPU-hour against a reviewed $1.50 cost: 50% margin. Written directly with a past
	// effective time; the operator API refuses past prices.
	cf := &computeFixture{costFixture: f, price: "gpp_test_h100"}
	f.exec(t, `
INSERT INTO app_gpu_prices (price_id, gpu_type, micros_per_gpu_hour, cost_micros_per_gpu_hour, effective_from)
VALUES ($1,$2,3000000,1500000,clock_timestamp()-interval '1 day')`, cf.price, computeGPUType)
	return cf
}

// enable starts charging the organization `ago` in the past (the operator API refuses the past).
func (f *computeFixture) enable(t *testing.T, ago time.Duration) {
	t.Helper()
	f.exec(t, `UPDATE app_organizations SET compute_billing_from=clock_timestamp()-make_interval(secs=>$2::float8) WHERE org_id=$1`, f.org, ago.Seconds())
}

// gpuWorker writes an allocation of gpus GPUs, ready readyAgo and (if released) released
// releasedAgo before now. readyAgo 0 means it never became ready.
func (f *computeFixture) gpuWorker(t *testing.T, id, gpuType string, gpus int, readyAgo, releasedAgo time.Duration, released bool) {
	t.Helper()
	state, updated := "running", time.Duration(0)
	if released {
		state, updated = "terminated", releasedAgo
	}
	reservation := `{"instances":1,"gpu_count":` + strconv.Itoa(gpus) + `,"gpu_type":"` + gpuType + `","hourly_cost_micros":1500000}`
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, org_revision_id, profile_id, placement, reservation, billable_from)
VALUES ($1,'local',$2,'spec-a',$3,'ctl',1,
  now()-interval '1 hour', now()-make_interval(secs=>$4::float8),
  $5,'rev_cost_1','nebius-h100','nebius',$6,
  CASE WHEN $7::float8 > 0 THEN now()-make_interval(secs=>$7::float8) END)`,
		id, f.app, state, updated.Seconds(), f.org, reservation, readyAgo.Seconds())
}

func (f *computeFixture) meter(t *testing.T) ComputeMeterReport {
	t.Helper()
	r, err := f.MeterCompute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *computeFixture) balance(t *testing.T) int64 {
	t.Helper()
	var b int64
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE((SELECT balance_micros FROM app_org_credit_accounts WHERE org_id=$1),0)`, f.org).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

type computeEntry struct {
	allocation string
	gpuMS      int64
	amount     int64
}

func (f *computeFixture) computeEntries(t *testing.T) []computeEntry {
	t.Helper()
	rows, err := f.pool.Query(f.ctx, `
SELECT allocation_id, gpu_ms, amount_micros FROM app_org_credit_entries WHERE org_id=$1 AND kind='compute' ORDER BY entry_id`, f.org)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []computeEntry
	for rows.Next() {
		var e computeEntry
		if err := rows.Scan(&e.allocation, &e.gpuMS, &e.amount); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func (f *computeFixture) grant(t *testing.T, amount int64) {
	t.Helper()
	if _, err := f.GrantCredit(f.ctx, f.org, amount, "test:"+strconv.FormatInt(time.Now().UnixNano(), 36)); err != nil {
		t.Fatal(err)
	}
}

func (f *computeFixture) events(t *testing.T, kind string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_events WHERE tenant_id=$1 AND kind=$2`, f.org, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPgComputeMeterChargesReadyToReleaseOnce(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 100_000_000)
	f.enable(t, 24*time.Hour)
	// 2 GPUs ready for exactly 90 s, then released; a start that never became ready.
	f.gpuWorker(t, "alloc-b8-ran", computeGPUType, 2, 100*time.Second, 10*time.Second, true)
	f.gpuWorker(t, "alloc-b8-failed", computeGPUType, 2, 0, 5*time.Second, true)

	r := f.meter(t)
	if r.Charges != 1 {
		t.Fatalf("report %+v", r)
	}
	want := ComputeChargeMicros(2, 90*time.Second, 3_000_000)
	entries := f.computeEntries(t)
	if len(entries) != 1 || entries[0].allocation != "alloc-b8-ran" || entries[0].gpuMS != 180_000 || entries[0].amount != want {
		t.Fatalf("entries %+v, want one of %d µ$ for 180000 GPU-ms", entries, want)
	}
	if got := f.balance(t); got != 100_000_000-want {
		t.Fatalf("balance %d", got)
	}
	// A second pass and four concurrent passes charge nothing more.
	f.meter(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.MeterCompute(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if entries := f.computeEntries(t); len(entries) != 1 || f.balance(t) != 100_000_000-want {
		t.Fatalf("repeated passes charged again: %+v balance %d", entries, f.balance(t))
	}
	// The failed start is still our cost in cost attribution, and the charge is revenue.
	costs, err := f.ConsoleCosts(f.ctx, f.owner, f.org, "", "24h")
	if err != nil {
		t.Fatal(err)
	}
	if costs.Totals.RevenueMicros != want || costs.Totals.Workers != 2 {
		t.Fatalf("cost totals %+v", costs.Totals)
	}
}

func TestPgComputeMeterIsOffUntilTheOperatorStartsIt(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 100_000_000)
	f.gpuWorker(t, "alloc-b8-free", computeGPUType, 1, 10*time.Minute, 0, false)
	if r := f.meter(t); r.Orgs != 0 || r.Charges != 0 {
		t.Fatalf("an organization without compute billing was metered: %+v", r)
	}
	// Starting now never reaches back over the ten minutes already run.
	if err := f.SetComputeBilling(f.ctx, f.org, timePtr(time.Now())); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE app_organizations SET compute_billing_from=compute_billing_from-interval '30 seconds' WHERE org_id=$1`, f.org)
	f.meter(t)
	entries := f.computeEntries(t)
	// Thirty seconds since the start, less the live lag that keeps charges behind release.
	if want := 30*time.Second - computeLiveLag; len(entries) != 1 || entries[0].gpuMS < want.Milliseconds() || entries[0].gpuMS > want.Milliseconds()+2_000 {
		t.Fatalf("expected about %v GPU time since the start, got %+v", want, entries)
	}
	// Stopping charges nothing more.
	if err := f.SetComputeBilling(f.ctx, f.org, nil); err != nil {
		t.Fatal(err)
	}
	if r := f.meter(t); r.Charges != 0 {
		t.Fatalf("stopped organization charged: %+v", r)
	}
}

func TestPgComputeMeterLeavesUnpricedAndCPUTimeFree(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 100_000_000)
	f.enable(t, time.Hour)
	f.gpuWorker(t, "alloc-b8-l40s", "L40S", 1, 5*time.Minute, 0, false)
	f.gpuWorker(t, "alloc-b8-cpu", "", 0, 5*time.Minute, 0, false)
	r := f.meter(t)
	if r.Charges != 0 || r.Unpriced != 2 || f.balance(t) != 100_000_000 {
		t.Fatalf("report %+v balance %d", r, f.balance(t))
	}
}

func TestPgComputeGraceThenSuspendAndTopUpPaysTheShortfall(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 1_000) // far less than the ten minutes already run
	f.enable(t, time.Hour)
	f.gpuWorker(t, "alloc-b8-burn", computeGPUType, 2, 10*time.Minute, 0, false)

	r := f.meter(t)
	if r.Charges != 1 || r.GraceStarted != 1 || r.Suspended != 0 {
		t.Fatalf("first pass %+v", r)
	}
	account, err := f.CreditAccount(f.ctx, f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if account.OwedMicros <= 0 || account.BalanceMicros != 0 || account.ComputeGraceEndsAt == nil {
		t.Fatalf("account during grace %+v", account)
	}
	if until := time.Until(*account.ComputeGraceEndsAt); until < 14*time.Minute || until > ComputeGrace {
		t.Fatalf("grace ends in %v", until)
	}
	if f.events(t, computeGraceKind) != 1 {
		t.Fatal("no credit_exhausted event")
	}
	// Owed credit refuses Model API requests until it is paid.
	key := f.costKey(t)
	if _, err := f.ReserveCredit(f.ctx, key, "", CreditRequest{Model: "m", AmountMicros: 0}); !errors.Is(err, ErrInsufficientCredit) {
		t.Fatalf("reserve while owing: %v", err)
	}
	// Still inside the grace period: running, not suspended.
	if r := f.meter(t); r.Suspended != 0 || r.GraceStarted != 0 {
		t.Fatalf("second pass %+v", r)
	}
	// Grace over: the billed app is suspended (its GPUs are then released), once.
	f.exec(t, `UPDATE app_org_credit_accounts SET compute_grace_started_at=clock_timestamp()-interval '16 minutes' WHERE org_id=$1`, f.org)
	if r := f.meter(t); r.Suspended != 1 {
		t.Fatalf("expected suspension: %+v", r)
	}
	var mode string
	if err := f.pool.QueryRow(f.ctx, `SELECT admission_mode FROM app_org_revision_state WHERE org_id=$1 AND app=$2`, f.org, f.app).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "suspended" || f.events(t, computeSuspendedKind) != 1 {
		t.Fatalf("mode %q events %d", mode, f.events(t, computeSuspendedKind))
	}
	if r := f.meter(t); r.Suspended != 0 {
		t.Fatalf("suspended twice: %+v", r)
	}
	// The top-up pays the shortfall first; the grace clock stops once credit is available.
	f.exec(t, `UPDATE app_allocations SET state='terminated', updated_at=clock_timestamp() WHERE allocation_id='alloc-b8-burn'`)
	f.meter(t)
	owed := -f.balance(t)
	if owed <= 0 {
		t.Fatalf("nothing owed: %d", owed)
	}
	f.grant(t, 50_000_000)
	if got := f.balance(t); got != 50_000_000-owed {
		t.Fatalf("balance after top-up %d, want %d", got, 50_000_000-owed)
	}
	f.meter(t)
	account, err = f.CreditAccount(f.ctx, f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if account.OwedMicros != 0 || account.ComputeGraceEndsAt != nil {
		t.Fatalf("account after top-up %+v", account)
	}
}

func TestPgComputeWarnsOnceWhenCreditRunsLow(t *testing.T) {
	f := newComputeFixture(t)
	// 2 GPUs at $3 burn $6 an hour; $2 covers 20 minutes, under the 30-minute runway.
	f.grant(t, 2_000_000)
	f.enable(t, time.Hour)
	f.gpuWorker(t, "alloc-b8-low", computeGPUType, 2, 2*time.Second, 0, false)
	if r := f.meter(t); r.Warned != 1 || r.GraceStarted != 0 {
		t.Fatalf("first pass %+v", r)
	}
	f.meter(t)
	if n := f.events(t, computeLowKind); n != 1 {
		t.Fatalf("credit_low events %d, want 1", n)
	}
}

func TestPgReplicaReadyStartsTheBillableClock(t *testing.T) {
	f := newComputeFixture(t)
	f.gpuWorker(t, "alloc-b8-ready", computeGPUType, 1, 0, 0, false)
	f.exec(t, `
INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ('alloc-b8-ready','agent',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`)
	f.exec(t, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, held,
  generation, restart_after_session, state)
VALUES ('replica-b8',$1,'spec-a','alloc-b8-ready',1,'http://127.0.0.1:9/echo',1,0,1,false,'starting')`, f.app)
	var from *time.Time
	read := func() {
		if err := f.pool.QueryRow(f.ctx, `SELECT billable_from FROM app_allocations WHERE allocation_id='alloc-b8-ready'`).Scan(&from); err != nil {
			t.Fatal(err)
		}
	}
	if read(); from != nil {
		t.Fatal("a starting replica made its allocation billable")
	}
	f.exec(t, `UPDATE app_replicas SET state='ready' WHERE replica_id='replica-b8'`)
	if read(); from == nil {
		t.Fatal("ready did not start the billable clock")
	}
	first := *from
	f.exec(t, `UPDATE app_replicas SET state='draining' WHERE replica_id='replica-b8'`)
	f.exec(t, `UPDATE app_replicas SET state='ready' WHERE replica_id='replica-b8'`)
	if read(); !from.Equal(first) {
		t.Fatal("a second ready moved the billable start")
	}
}

func TestPgGPUPricesAndChargingStartAreValidated(t *testing.T) {
	f := newComputeFixture(t)
	now := time.Now()
	cases := []struct {
		name string
		p    GPUPrice
		want error
	}{
		{"50% margin", GPUPrice{GPUType: "A100", MicrosPerGPUHour: 4_000_000, CostMicrosPerGPUHour: 2_000_000, EffectiveFrom: now.Add(time.Hour)}, nil},
		{"exactly the 40% floor", GPUPrice{GPUType: "A100", MicrosPerGPUHour: 5_000_000, CostMicrosPerGPUHour: 3_000_000, EffectiveFrom: now.Add(2 * time.Hour)}, nil},
		{"below the floor", GPUPrice{GPUType: "A100", MicrosPerGPUHour: 4_900_000, CostMicrosPerGPUHour: 3_000_000, EffectiveFrom: now.Add(3 * time.Hour)}, ErrGPUPriceInvalid},
		{"in the past", GPUPrice{GPUType: "A100", MicrosPerGPUHour: 4_000_000, CostMicrosPerGPUHour: 2_000_000, EffectiveFrom: now.Add(-time.Hour)}, ErrGPUPriceInvalid},
		{"no type", GPUPrice{MicrosPerGPUHour: 4_000_000, CostMicrosPerGPUHour: 2_000_000, EffectiveFrom: now.Add(time.Hour)}, ErrGPUPriceInvalid},
		{"same type and time", GPUPrice{GPUType: "A100", MicrosPerGPUHour: 4_000_000, CostMicrosPerGPUHour: 2_000_000, EffectiveFrom: now.Add(time.Hour)}, ErrGPUPriceExists},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := f.AddGPUPrice(f.ctx, c.p); !errors.Is(err, c.want) {
				t.Fatalf("AddGPUPrice = %v, want %v", err, c.want)
			}
		})
	}
	prices, err := f.GPUPrices(f.ctx)
	if err != nil || len(prices) != 3 {
		t.Fatalf("prices %+v %v", prices, err)
	}
	if err := f.SetComputeBilling(f.ctx, f.org, timePtr(now.Add(-time.Hour))); !errors.Is(err, ErrComputeBillingInvalid) {
		t.Fatalf("past start: %v", err)
	}
	if err := f.SetComputeBilling(f.ctx, "org_missing", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing org: %v", err)
	}
}

// costKey issues a Model APIs key for the fixture organization.
func (f *computeFixture) costKey(t *testing.T) string {
	t.Helper()
	key, err := f.IssueOrgServiceKey(f.ctx, f.owner, f.org, "b8-key", []string{OrgInvokeModels}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	return key.Token
}

func timePtr(t time.Time) *time.Time { return &t }

// A terminal allocation is charged to the moment it was released, however often its row is
// written afterwards (an epoch bump moves updated_at on terminal rows).
func TestPgComputeMeterBillsToTheReleaseNotTheLastWrite(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 100_000_000)
	f.enable(t, 24*time.Hour)
	f.gpuWorker(t, "alloc-b8-bumped", computeGPUType, 1, 100*time.Second, 40*time.Second, true)
	f.meter(t)
	want := ComputeChargeMicros(1, 60*time.Second, 3_000_000)
	f.exec(t, `UPDATE app_allocations SET controller_epoch=controller_epoch+1, updated_at=now() WHERE allocation_id='alloc-b8-bumped'`)
	f.meter(t)
	if entries := f.computeEntries(t); len(entries) != 1 || entries[0].amount != want {
		t.Fatalf("entries after an epoch bump %+v, want one of %d", entries, want)
	}
	// A running allocation released later is closed at its release, set once by the trigger.
	f.gpuWorker(t, "alloc-b8-live", computeGPUType, 1, 100*time.Second, 0, false)
	f.exec(t, `UPDATE app_allocations SET state='terminated', updated_at=now() WHERE allocation_id='alloc-b8-live'`)
	var released time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT released_at FROM app_allocations WHERE allocation_id='alloc-b8-live'`).Scan(&released); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE app_allocations SET detail='later', updated_at=now()+interval '1 hour' WHERE allocation_id='alloc-b8-live'`)
	var again time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT released_at FROM app_allocations WHERE allocation_id='alloc-b8-live'`).Scan(&again); err != nil || !again.Equal(released) {
		t.Fatalf("released_at moved: %v -> %v %v", released, again, err)
	}
}

// One organization that cannot be metered never stops the others.
func TestPgComputeMeterKeepsGoingPastAFailingOrganization(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 100_000_000)
	f.enable(t, 24*time.Hour)
	f.gpuWorker(t, "alloc-b8-good", computeGPUType, 1, 100*time.Second, 40*time.Second, true)
	// A second organization, sorted first, whose allocation's reservation is malformed.
	owner, _, err := f.IssueLocalIdentity(f.ctx, "b8-poison", "b8-poison@example.test")
	if err != nil {
		t.Fatal(err)
	}
	poison, err := f.CreateOrganization(f.ctx, owner, "b8-poison")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE app_organizations SET compute_billing_from=now()-interval '1 day' WHERE org_id=$1`, poison.ID)
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  org_id, reservation, billable_from)
VALUES ('alloc-b8-poison','local','poison','spec-a','running','ctl',1,$1,'{not json',now()-interval '1 minute')`, poison.ID)
	r, err := f.MeterCompute(f.ctx)
	if err == nil || r.Failed != 1 || r.Charges != 1 {
		t.Fatalf("report %+v err %v: want the good org charged and the poison one reported", r, err)
	}
}

// Turning an organization on before its GPU type has a price loses nothing: the running
// allocation is held and charged from the moment a price takes effect, never before it.
func TestPgComputeMeterChargesFromWhenAPriceTakesEffect(t *testing.T) {
	f := newComputeFixture(t)
	f.grant(t, 100_000_000)
	f.enable(t, time.Hour)
	f.gpuWorker(t, "alloc-b8-a10", "A10", 1, 10*time.Minute, 0, false)
	if r := f.meter(t); r.Charges != 0 || r.Unpriced != 1 {
		t.Fatalf("unpriced pass %+v", r)
	}
	f.exec(t, `
INSERT INTO app_gpu_prices (price_id, gpu_type, micros_per_gpu_hour, cost_micros_per_gpu_hour, effective_from)
VALUES ('gpp_test_a10','A10',3000000,1500000,now()-interval '60 seconds')`)
	f.meter(t)
	entries := f.computeEntries(t)
	// From the price's effective time (rounded up to a second) to now less the live lag.
	if want := 60*time.Second - computeLiveLag; len(entries) != 1 || entries[0].gpuMS > want.Milliseconds()+1_000 || entries[0].gpuMS < want.Milliseconds()-2_000 {
		t.Fatalf("entries %+v, want about %v of GPU time", entries, want)
	}
}

// A grace period that ended while nothing ran does not carry over to an app started later.
func TestPgComputeGraceClearsWhenNothingRuns(t *testing.T) {
	f := newComputeFixture(t)
	f.enable(t, time.Hour)
	f.gpuWorker(t, "alloc-b8-ended", computeGPUType, 1, 5*time.Minute, time.Minute, true)
	f.exec(t, `INSERT INTO app_org_credit_accounts (org_id, compute_grace_started_at) VALUES ($1, now()-interval '1 hour')`, f.org)
	f.meter(t)
	var grace *time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT compute_grace_started_at FROM app_org_credit_accounts WHERE org_id=$1`, f.org).Scan(&grace); err != nil {
		t.Fatal(err)
	}
	if grace != nil {
		t.Fatalf("stale grace kept: %v", grace)
	}
	f.gpuWorker(t, "alloc-b8-new", computeGPUType, 1, time.Minute, 0, false)
	if r := f.meter(t); r.Suspended != 0 || r.GraceStarted != 1 {
		t.Fatalf("a new app was suspended without its own grace: %+v", r)
	}
}
