package appdir

import (
	"context"
	"errors"
	"github.com/semaphoreinf/platform/pkg/provisioning"
	"testing"
	"time"
)

func TestPgProviderSupplyFencesEpochAndRecomputesExpiry(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0092_provider_supply.sql"); err != nil {
		t.Fatal(err)
	}
	m, err := s.Join(ctx, KindController, "supply-controller", "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	snapshot := provisioning.Snapshot{Version: provisioning.Version, Scope: provisioning.Scope{Provider: "fixture", Profile: "image-a", Placement: "zone-a", Epoch: m.Epoch}, ObservedAt: now, ExpiresAt: now.Add(time.Minute), Facts: provisioning.Facts{Account: provisioning.Ready, Image: provisioning.Ready, Quota: provisioning.Ready, Offered: provisioning.Ready, AvailableMachines: 1}}
	if err := s.RecordProviderSupply(ctx, m, snapshot); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ReadProviderSupply(ctx)
	if err != nil || len(rows) != 1 || rows[0].Reason != "" {
		t.Fatalf("read %+v %v", rows, err)
	}
	// Earlier observations cannot overwrite a newer failure from the same incarnation.
	failed := snapshot
	failed.ObservedAt = now.Add(time.Millisecond)
	failed.ExpiresAt = failed.ObservedAt.Add(time.Minute)
	failed.Failed = true
	if err := s.RecordProviderSupply(ctx, m, failed); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProviderSupply(ctx, m, snapshot); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.ReadProviderSupply(ctx)
	if rows[0].Reason != "stale" && rows[0].Reason != "observation_failed" {
		t.Fatal(rows)
	}
	newMember, err := s.Join(ctx, KindController, m.ID, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProviderSupply(ctx, m, snapshot); !errors.Is(err, ErrFenced) {
		t.Fatalf("old epoch accepted %v", err)
	}
	rows, _ = s.ReadProviderSupply(ctx)
	if rows[0].Reason != "controller_fenced" {
		t.Fatal(rows)
	}
	snapshot.Scope.Epoch = newMember.Epoch
	snapshot.ObservedAt = now.Add(-2 * time.Minute)
	snapshot.ExpiresAt = now.Add(-time.Minute)
	if err := s.RecordProviderSupply(ctx, newMember, snapshot); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.ReadProviderSupply(ctx)
	if rows[0].Reason != "stale" {
		t.Fatal(rows)
	}
}

type supplyFixtureObserver struct{ facts provisioning.Facts }

type blockedInventoryProvider struct{ PreparedRevisionProvider }

func (p blockedInventoryProvider) List(ctx context.Context, _ string) ([]ProviderResource, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPgFleetSlowSupplierDoesNotBlockHealthyStartsOrLeaseRenewal(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	f.scaling(1, 1)
	for _, p := range f.fleet.placements {
		if p.Name == "aws-l4" {
			p.Allocator.cfg.Provider = blockedInventoryProvider{f.cheap}
		}
	}
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	cfg := f.cfg
	cfg.Tick = 10 * time.Millisecond
	go func() { done <- RunFleet(ctx, f.fleet, cfg) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("provider loop did not honor cancellation")
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.dear.launched() == 1 {
			if f.cheap.launched() != 0 {
				t.Fatal("slow supplier received start")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("healthy supplier was blocked by another supplier's inventory read")
}

func (o supplyFixtureObserver) ObserveSupply(context.Context) (provisioning.Facts, error) {
	return o.facts, nil
}

func TestPgFleetSkipsUnobservedSupplierAndPreservesSharedDemand(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	f.scaling(2, 2)
	monitor, err := provisioning.NewMonitor(provisioning.Scope{Provider: "aws", Profile: "pinned", Placement: "zone", Epoch: f.fleet.placements[0].Allocator.member.Epoch}, supplyFixtureObserver{provisioning.Facts{Account: provisioning.Ready, Image: provisioning.Ready, Quota: provisioning.Ready, Offered: provisioning.Ready, AvailableMachines: 1}})
	if err != nil {
		t.Fatal(err)
	}
	f.fleet.placements[1].Supply = monitor
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 2 || f.cheap.launched() != 0 || f.dear.launched() != 2 {
		t.Fatalf("fallback %+v %v cheap=%d dear=%d", report, err, f.cheap.launched(), f.dear.launched())
	}
	// The unavailable supplier never gains an allocation; a second pass does not duplicate
	// the healthy provider's workers or bypass the app's global maximum.
	report, err = f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 0 || f.dear.launched() != 2 {
		t.Fatalf("global demand %+v %v", report, err)
	}
}
