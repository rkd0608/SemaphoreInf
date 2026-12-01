package appdir

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestPgQueuedAdmissionAndSuspensionReconciliation(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	key, _, err := s.IssueLocalIdentity(ctx, "traffic-owner", "traffic-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "traffic")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, key, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	join := func() Member {
		t.Helper()
		m, err := dir.Join(ctx, KindAgent, "traffic-agent", "local", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := join()
	const replica = "traffic-replica"
	if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: replica, Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
		t.Fatalf("claim initial worker: %v", err)
	}
	if err := dir.Transition(ctx, m, replica, StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "traffic-gateway", TTL: time.Minute, QueueTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	held, err := g.Acquire(ctx, org.ID, app)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, held); err != nil {
		t.Fatal(err)
	}
	queued := make(chan error, 1)
	go func() {
		_, err := g.Acquire(ctx, org.ID, app)
		queued <- err
	}()
	for deadline := time.Now().Add(2 * time.Second); ; {
		var waiting int
		if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM app_waiters WHERE app=$1", app).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("request never entered the admission queue")
		}
		time.Sleep(10 * time.Millisecond)
	}
	other, _, err := s.IssueLocalIdentity(ctx, "traffic-other", "traffic-other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetOrgAppTraffic(ctx, other, org.ID, app, "pause"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-organization pause returned %v", err)
	}
	if _, err := s.SetOrgAppTraffic(ctx, key, org.ID, app, "pause"); err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, held, "closed", false); err != nil {
		t.Fatal(err)
	}
	if err := <-queued; !errors.Is(err, appcontrol.ErrAppPaused) {
		t.Fatalf("queued request bypassed pause after a slot became free: %v", err)
	}
	if rows := usageFor(t, s, held.SessionID); len(rows) != 1 {
		t.Fatalf("expected exactly one usage row for the pinned session: %+v", rows)
	}
	if err := dir.BeginRetirement(ctx, m, replica); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("paused current worker should stay warm: %v", err)
	}
	if _, err := s.SetOrgAppTraffic(ctx, key, org.ID, app, "suspend"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Admit(ctx, g.member, org.ID, app, digest); !errors.Is(err, appcontrol.ErrAppSuspended) {
		t.Fatalf("direct directory admission bypassed suspension: %v", err)
	}
	if err := dir.BeginRetirement(ctx, m, replica); err != nil {
		t.Fatal(err)
	}
	// A lost epoch establishes fencing, not physical cleanup. Only the next epoch's
	// successful host reap is allowed to settle the old worker as removed.
	newMember := join()
	if current, err := s.OrgApp(ctx, key, org.ID, app); err != nil || current.TrafficPhase != "cleanup_pending" {
		t.Fatalf("lost worker counted as released: %+v, %v", current, err)
	}
	if _, err := s.SetOrgAppTraffic(ctx, key, org.ID, app, "resume"); !errors.Is(err, ErrSuspensionPending) {
		t.Fatalf("resumed before orphan stop confirmation: %v", err)
	}
	if err := dir.ConfirmStopped(ctx, m, []string{replica}); !errors.Is(err, ErrFenced) {
		t.Fatalf("old epoch acknowledged the stop: %v", err)
	}
	if err := dir.ConfirmReaped(ctx, newMember); err != nil {
		t.Fatal(err)
	}
	staged, err := s.StageOrgDeployment(ctx, key, org.ID, app, "while-suspended", raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := dir.ClaimSlot(ctx, newMember, SlotClaim{ReplicaID: "unexpected", Host: "127.0.0.1", Port: 9876}); err != nil || ok {
		t.Fatalf("suspended worker claimed capacity for a staged deployment: %v, %v", ok, err)
	}
	if _, err := s.PromoteOrgDeployment(ctx, key, org.ID, app, staged.ID); !errors.Is(err, ErrOrgConflict) {
		t.Fatalf("promoted while suspended: %v", err)
	}
	if current, err := s.SetOrgAppTraffic(ctx, key, org.ID, app, "resume"); err != nil || current.TrafficPhase != "warming" {
		t.Fatalf("resume after reaping: %+v, %v", current, err)
	}
}

func TestPgPreparedReplicaLossClearsCleanupAfterProviderConfirmation(t *testing.T) {
	f := newPreparedFleet(t)
	f.scale(ScaleReport{Allocated: 1})
	allocation := f.open()[f.active()][0]
	const replica = "lost-prepared-replica"
	f.ready(allocation, replica)
	f.exec("UPDATE app_members SET expires_at=now()-interval '1 second' WHERE member_id=$1", allocation)
	if _, err := f.s.Sweep(f.ctx); err != nil {
		t.Fatal(err)
	}
	appStatus := func(phase string) {
		t.Helper()
		app, err := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, fleetApp)
		if err != nil || app.TrafficPhase != phase {
			t.Fatalf("wanted traffic phase %s, got %+v: %v", phase, app, err)
		}
	}
	if _, err := f.s.SetOrgAppTraffic(f.ctx, f.key, f.org, fleetApp, "suspend"); err != nil {
		t.Fatal(err)
	}
	appStatus("cleanup_pending")
	if err := f.alloc.Release(f.ctx, allocation); err != nil {
		t.Fatal(err)
	}
	appStatus("cleanup_pending")
	if _, err := f.s.SetOrgAppTraffic(f.ctx, f.key, f.org, fleetApp, "resume"); !errors.Is(err, ErrSuspensionPending) {
		t.Fatalf("resume before provider confirmation: %v", err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	appStatus("suspended")
	if state, held, _ := replicaRow(t, f.s, replica); state != StateLost || held != 0 || f.innerCleanup(allocation) != "unobserved" {
		t.Fatalf("expected the lost replica and unobserved inner cleanup to remain, got %s with %d held", state, held)
	}
	if app, err := f.s.SetOrgAppTraffic(f.ctx, f.key, f.org, fleetApp, "resume"); err != nil || app.TrafficPhase != "warming" {
		t.Fatalf("resume after provider confirmation: %+v, %v", app, err)
	}
	if app, err := f.s.DeleteOrgApp(f.ctx, f.key, f.org, fleetApp); err != nil || app.Phase != "deleted" || app.UnreleasedReplicas != 0 {
		t.Fatalf("delete after provider confirmation: %+v, %v", app, err)
	}
	if org, err := f.s.ArchiveOrganization(f.ctx, f.key, f.org); err != nil || org.Phase != "archived" || org.UnreleasedReplicas != 0 {
		t.Fatalf("archive after provider confirmation: %+v, %v", org, err)
	}
}
