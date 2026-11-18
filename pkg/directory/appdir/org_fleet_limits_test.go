package appdir

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestQuotaRefusalBoundsEveryLimit(t *testing.T) {
	gpuWorker := reservationUnits{Instances: 1, GPUCount: 2, HourlyCostMicros: 5_000_000}
	cases := []struct {
		name   string
		limits FleetLimits
		used   FleetUsage
		want   string
	}{
		{"no limits", FleetLimits{}, FleetUsage{Allocations: 99, GPUs: 99, HourlyCostMicros: 1 << 40, CreatesLastMinute: 99}, ""},
		{"room for one more", FleetLimits{MaxAllocations: 2}, FleetUsage{Allocations: 1}, ""},
		{"allocations full", FleetLimits{MaxAllocations: 2}, FleetUsage{Allocations: 2}, "allocations"},
		{"GPUs exactly fit", FleetLimits{MaxGPUs: 4}, FleetUsage{GPUs: 2}, ""},
		{"GPUs exceed", FleetLimits{MaxGPUs: 3}, FleetUsage{GPUs: 2}, "GPUs"},
		{"cost exactly fits", FleetLimits{MaxHourlyCostMicros: 10_000_000}, FleetUsage{HourlyCostMicros: 5_000_000}, ""},
		{"cost exceeds", FleetLimits{MaxHourlyCostMicros: 9_999_999}, FleetUsage{HourlyCostMicros: 5_000_000}, "hourly cost"},
		{"cost sum overflows", FleetLimits{MaxHourlyCostMicros: math.MaxInt64}, FleetUsage{HourlyCostMicros: math.MaxInt64 - 1}, "hourly cost"},
		{"create rate reached", FleetLimits{MaxCreatesPerMinute: 3}, FleetUsage{CreatesLastMinute: 3}, "creates"},
		{"create rate below", FleetLimits{MaxCreatesPerMinute: 3}, FleetUsage{CreatesLastMinute: 2}, ""},
	}
	for _, c := range cases {
		got := quotaRefusal(c.limits, c.used, gpuWorker)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Fatalf("%s: refusal %q, want %q", c.name, got, c.want)
		}
	}
}

func (f *preparedFleet) setFleetLimits(u FleetLimitsUpdate) {
	f.t.Helper()
	if err := f.s.UpdateOrgFleetLimits(f.ctx, f.org, u); err != nil {
		f.t.Fatal(err)
	}
}

func intp(v int) *int     { return &v }
func i64p(v int64) *int64 { return &v }

func TestPgOrgFleetLimitsBoundCreatesIncludingUnsettledAllocations(t *testing.T) {
	f := newPreparedFleet(t)
	f.alloc.cfg.Pricing = Pricing{InstanceMicrosPerHour: 1_000_000}
	if err := f.s.UpdateOrgFleetLimits(f.ctx, f.org, FleetLimitsUpdate{}); !errors.Is(err, ErrOrgConflict) {
		t.Fatalf("an empty limit update was accepted: %v", err)
	}
	if err := f.s.UpdateOrgFleetLimits(f.ctx, "org_missing", FleetLimitsUpdate{MaxGPUs: intp(1)}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("limits for a missing organization: %v", err)
	}
	f.setFleetLimits(FleetLimitsUpdate{MaxAllocations: intp(1)})
	f.scale(ScaleReport{Allocated: 1})
	revA := f.active()
	allocA := f.open()[revA][0]
	all, err := f.alloc.Allocations(f.ctx, fleetApp)
	if err != nil || !strings.Contains(all[0].Reservation, `"hourly_cost_micros":1000000`) {
		t.Fatalf("reservation did not record the price: %+v %v", all, err)
	}
	// Queued demand wants a second worker and a staged candidate wants a surge worker: the
	// organization's allocation limit refuses both, and nothing reaches the provider.
	gateway, err := f.s.Join(f.ctx, KindGateway, "fleet-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.s.AddWaiter(f.ctx, gateway, fleetApp, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	f.stage("b")
	creates := f.provider.creates
	f.scale(ScaleReport{QuotaRefused: 2})
	if f.provider.creates != creates {
		t.Fatal("a quota refusal reached the provider")
	}
	// A cost limit with room for one more worker admits the scale-out and refuses the surge.
	f.setFleetLimits(FleetLimitsUpdate{MaxAllocations: intp(3), MaxHourlyCostMicros: i64p(2_500_000)})
	f.scale(ScaleReport{Allocated: 1, QuotaRefused: 1})
	// The create rate bounds new workers even with cost room.
	f.setFleetLimits(FleetLimitsUpdate{MaxHourlyCostMicros: i64p(0), MaxCreatesPerMinute: intp(2)})
	f.scale(ScaleReport{QuotaRefused: 1})
	// Both workers serve, so moving their creates out of the rate window does not make them dead.
	for i, id := range f.open()[revA] {
		f.ready(id, "replica-"+string(rune('a'+i)))
	}
	f.exec(`UPDATE app_allocations SET created_at=created_at-interval '2 minutes'`)
	f.scale(ScaleReport{CandidateAllocated: 1})
	fleet, err := f.s.OrgFleet(f.ctx, f.org)
	if err != nil || fleet.Usage.Allocations != 3 || fleet.Usage.HourlyCostMicros != 3_000_000 || fleet.Limits.MaxAllocations != 3 {
		t.Fatalf("fleet view: %+v %v", fleet, err)
	}
	// A release whose termination is not confirmed still counts: quota is held until then.
	f.provider.termFails = 5
	if err := f.alloc.Release(f.ctx, allocA); err == nil {
		t.Fatal("a failed termination reported success")
	}
	if fleet, _ := f.s.OrgFleet(f.ctx, f.org); fleet.Usage.Allocations != 3 {
		t.Fatalf("an unconfirmed release stopped counting: %+v", fleet.Usage)
	}
	var reason string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT release_reason FROM app_allocations WHERE allocation_id=$1`, allocA).Scan(&reason); err != nil || reason != ReleaseOperator {
		t.Fatalf("release reason %q %v", reason, err)
	}
	// Clearing every limit removes the row.
	f.setFleetLimits(FleetLimitsUpdate{MaxAllocations: intp(0), MaxCreatesPerMinute: intp(0)})
	if fleet, _ := f.s.OrgFleet(f.ctx, f.org); !reflect.DeepEqual(fleet.Limits, FleetLimits{}) {
		t.Fatalf("cleared limits remain: %+v", fleet.Limits)
	}
}

func TestPgGPUTypeLimitIncludesUnsettledAllocationsAcrossClusters(t *testing.T) {
	f := newPreparedFleet(t)
	h100 := f.deployPreparedApp(f.key, f.org, "h100-app", "H100")
	l40s := f.deployPreparedApp(f.key, f.org, "l40s-app", "L40S")
	f.setFleetLimits(FleetLimitsUpdate{MaxGPUsByType: map[string]*int{"H100": intp(1), "L40S": intp(2)}})
	cfg := f.alloc.cfg
	cfg.Cluster = "c2"
	cfg.ID = "ctl-c2"
	other, err := NewAllocator(f.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}

	f.provider.mode = "ambiguous_created"
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, "h100-app", h100, 2)
	if err != nil || first.State != AllocUnknown {
		t.Fatalf("ambiguous create: %+v %v", first, err)
	}
	creates := f.provider.creates
	if _, err := other.AllocatePreparedRevision(f.ctx, f.org, "h100-app", h100, 2); !errors.Is(err, ErrOrgQuota) {
		t.Fatalf("unknown H100 should use quota across clusters: %v", err)
	}
	if f.provider.creates != creates {
		t.Fatal("a quota refusal reached the provider")
	}
	f.provider.mode = "ok"
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, "l40s-app", l40s, 2); err != nil {
		t.Fatalf("the H100 cap should allow the other GPU type: %v", err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.provider.termFails = 1
	if err := f.alloc.Release(f.ctx, first.ID); err == nil {
		t.Fatal("expected incomplete H100 termination")
	}
	if _, err := other.AllocatePreparedRevision(f.ctx, f.org, "h100-app", h100, 2); !errors.Is(err, ErrOrgQuota) {
		t.Fatalf("terminating H100 should still use quota: %v", err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := other.AllocatePreparedRevision(f.ctx, f.org, "h100-app", h100, 2); !errors.Is(err, ErrOrgQuota) {
		t.Fatalf("successful terminate request should hold quota until observed: %v", err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if allocation := state(t, f.alloc, first.ID); allocation.State != AllocTerminated {
		t.Fatalf("expected provider-confirmed termination, got %+v", allocation)
	}
	if _, err := other.AllocatePreparedRevision(f.ctx, f.org, "h100-app", h100, 2); err != nil {
		t.Fatalf("confirmed release should free quota: %v", err)
	}
	f.setFleetLimits(FleetLimitsUpdate{MaxGPUsByType: map[string]*int{"H100": intp(0)}})
	fleet, err := f.s.OrgFleet(f.ctx, f.org)
	if err != nil || !reflect.DeepEqual(fleet.Limits.MaxGPUsByType, map[string]int{"L40S": 2}) ||
		!reflect.DeepEqual(fleet.Usage.GPUsByType, map[string]int{"H100": 1, "L40S": 1}) {
		t.Fatalf("unexpected operator fleet view: %+v %v", fleet, err)
	}
}

func TestPgIdleRetirementWaitsForTheCooldown(t *testing.T) {
	f := newPreparedFleet(t)
	f.cfg.IdleAfter, f.cfg.RetireCooldown = time.Second, time.Minute
	gateway, err := f.s.Join(f.ctx, KindGateway, "fleet-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	queue := func() {
		t.Helper()
		for range 3 {
			if _, err := f.s.AddWaiter(f.ctx, gateway, fleetApp, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.scale(ScaleReport{Allocated: 1})
	queue()
	f.scale(ScaleReport{Allocated: 1})
	readyAll := func() {
		t.Helper()
		for i, id := range f.open()[f.active()] {
			var n int
			if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_replicas WHERE agent_id=$1`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				f.ready(id, "replica-"+id+"-"+string(rune('a'+i)))
			}
		}
	}
	readyAll()
	f.exec(`DELETE FROM app_waiters`)
	// Surplus capacity created within the cooldown is not retired yet.
	f.scale(ScaleReport{})
	f.exec(`UPDATE app_allocations SET created_at=created_at-interval '2 minutes'`)
	f.scale(ScaleReport{Retired: 1})
	var idle int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_allocations WHERE release_reason='idle' AND released_at IS NOT NULL`).Scan(&idle); err != nil || idle != 1 {
		t.Fatalf("idle release not recorded: %d %v", idle, err)
	}
	// Demand returns and goes again. A recent idle retirement does not hold the next one back;
	// only recently created capacity does.
	queue()
	f.scale(ScaleReport{Allocated: 1})
	readyAll()
	f.exec(`DELETE FROM app_waiters`)
	f.scale(ScaleReport{})
	f.exec(`UPDATE app_allocations SET created_at=created_at-interval '2 minutes'`)
	f.scale(ScaleReport{Retired: 1})
	if open := f.open()[f.active()]; len(open) != 1 {
		t.Fatalf("retirement went below the warm floor: %v", open)
	}
}

// 2026-11-18 local burst: three idle surplus workers were retired one per two-minute cooldown,
// 321 s in all. Once idle past the idle period and the post-scale-up cooldown, every surplus
// worker is retired in the same pass, never below the warm floor.
func TestPgIdleSurplusIsRetiredTogether(t *testing.T) {
	f := newPreparedFleet(t)
	spec := f.spec
	spec.Name = "wide"
	spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = 1, 4
	deployed, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, "wide", f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(deployed.ActiveRevision)
	f.exec(`UPDATE app_org_revision_state SET admission_mode='suspended' WHERE app=$1`, fleetApp)
	f.cfg.IdleAfter, f.cfg.RetireCooldown = time.Second, time.Minute
	gateway, err := f.s.Join(f.ctx, KindGateway, "wide-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if _, err := f.s.AddWaiter(f.ctx, gateway, "wide", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	f.scale(ScaleReport{Allocated: 4})
	ids := f.open()[deployed.ActiveRevision]
	if len(ids) != 4 {
		t.Fatalf("burst scaled to %d workers, want 4", len(ids))
	}
	for i, id := range ids {
		f.ready(id, fmt.Sprintf("wide-replica-%d", i))
	}
	f.exec(`DELETE FROM app_waiters`)
	// Inside the post-scale-up cooldown nothing is retired.
	f.exec(`UPDATE app_replicas SET updated_at=updated_at-interval '5 seconds'`)
	f.scale(ScaleReport{})
	// Past it, the three surplus workers go in one pass and the warm floor stays.
	f.exec(`UPDATE app_allocations SET created_at=created_at-interval '2 minutes'`)
	f.scale(ScaleReport{Retired: 3})
	if open := f.open()[deployed.ActiveRevision]; len(open) != 1 {
		t.Fatalf("after retirement %d workers remain, want the warm floor of 1", len(open))
	}
	f.scale(ScaleReport{})
}
