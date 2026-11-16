package appdir

import (
	"errors"
	"strings"
	"testing"
)

func TestPgAppFleetBudgetsAcrossClusters(t *testing.T) {
	f := newPreparedFleet(t)
	const app, sibling = "voice", "studio"
	revision := f.deployPreparedApp(f.key, f.org, app, "H100")
	siblingRevision := f.deployPreparedApp(f.key, f.org, sibling, "H100")
	f.alloc.cfg.Pricing = Pricing{InstanceMicrosPerHour: 1_000_000}
	cfg := f.alloc.cfg
	cfg.Cluster, cfg.ID = "c2", "other-controller"
	cfg.Provider = &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}
	other, err := NewAllocator(f.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	setApp := func(u FleetLimitsUpdate) {
		t.Helper()
		if err := f.s.UpdateFleetLimits(f.ctx, f.org, app, u); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(a *Allocator, name, rev, reason string) {
		t.Helper()
		provider := a.cfg.Provider.(*preparedFake)
		calls := provider.creates
		_, err := a.AllocatePreparedRevision(f.ctx, f.org, name, rev, 2)
		if !errors.Is(err, ErrOrgQuota) || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected quota refusal (%s), got %v", reason, err)
		}
		if provider.creates != calls {
			t.Fatal("refusal reached the provider")
		}
	}

	setApp(FleetLimitsUpdate{MaxGPUs: intp(1)})
	f.setFleetLimits(FleetLimitsUpdate{MaxAllocations: intp(2)})
	first, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, app, revision, 2)
	if err != nil {
		t.Fatal(err)
	}
	refused(other, app, revision, "app voice: GPUs")
	if _, err := other.AllocatePreparedRevision(f.ctx, f.org, sibling, siblingRevision, 2); err != nil {
		t.Fatalf("another app should have its own budget: %v", err)
	}
	refused(f.alloc, sibling, siblingRevision, "allocations 2+1")
	f.setFleetLimits(FleetLimitsUpdate{MaxAllocations: intp(0)})
	setApp(FleetLimitsUpdate{MaxGPUs: intp(0), MaxHourlyCostMicros: i64p(1_500_000)})
	refused(other, app, revision, "app voice: hourly cost")
	view, err := f.s.Fleet(f.ctx, f.org, app)
	if err != nil || view.Usage.Allocations != 1 || view.Usage.GPUs != 1 ||
		view.Usage.GPUsByType["H100"] != 1 || view.Usage.HourlyCostMicros != 1_000_000 {
		t.Fatalf("unexpected app-scoped usage: %+v %v", view, err)
	}
	setApp(FleetLimitsUpdate{MaxHourlyCostMicros: i64p(0), MaxCreatesPerMinute: intp(1)})
	if err := f.alloc.Release(f.ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := state(t, f.alloc, first.ID); got.State != AllocTerminated {
		t.Fatalf("the first allocation should already be released: %+v", got)
	}
	refused(other, app, revision, "app voice: 1 creates in the last minute")
	f.exec("UPDATE app_allocations SET created_at=now()-interval '2 minutes' WHERE allocation_id=$1", first.ID)
	if _, err := other.AllocatePreparedRevision(f.ctx, f.org, app, revision, 2); err != nil {
		t.Fatalf("create outside the rate window should be accepted: %v", err)
	}
}
