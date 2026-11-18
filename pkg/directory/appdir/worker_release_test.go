package appdir

import (
	"errors"
	"testing"
	"time"
)

func TestPgOperatorReleaseDrainsBeforeTerminating(t *testing.T) {
	f := newPreparedFleet(t)
	f.cfg.MaxAllocations = 1
	f.cfg.StaleGrace = time.Minute
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	id := f.open()[revision][0]
	worker := f.ready(id, "release-replica")
	f.exec("UPDATE app_replicas SET capacity=2,gateway_path_generation=generation WHERE replica_id='release-replica'")
	gateway, err := f.s.Join(f.ctx, KindGateway, "release-gateway", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := f.s.Admit(f.ctx, gateway, f.org, fleetApp, f.digest(f.spec))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Connected(f.ctx, gateway, pinned.SessionID); err != nil {
		t.Fatal(err)
	}

	request, err := f.s.RequestPreparedWorkerRelease(f.ctx, id)
	if err != nil || request.RequestedAt.IsZero() {
		t.Fatalf("request release: %+v %v", request, err)
	}
	repeat, err := f.s.RequestPreparedWorkerRelease(f.ctx, id)
	if err != nil || !repeat.RequestedAt.Equal(request.RequestedAt) {
		t.Fatalf("repeat should return the same request: %+v %v", repeat, err)
	}
	if _, err := f.s.Admit(f.ctx, gateway, f.org, fleetApp, f.digest(f.spec)); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("draining worker admitted a second session into its spare slot: %v", err)
	}
	status := func(phase string, held int) {
		t.Helper()
		st, err := f.s.PreparedWorkerStatus(f.ctx, id)
		if err != nil || st.Phase != phase || st.ReleaseRequestedAt == nil ||
			len(st.Replicas) != 1 || st.Replicas[0].Held != held {
			t.Fatalf("want %s with %d held: %+v %v", phase, held, st, err)
		}
	}
	status("draining", 1)

	// The new controller must discover the request from the allocation ledger.
	f.alloc = newAllocator(t, f.s, f.provider)
	f.cfg.Allocator = f.alloc
	f.scale(ScaleReport{})
	if f.provider.running() != 1 {
		t.Fatal("worker exited while the session was pinned")
	}
	d := f.s.PreparedWorkers()
	if err := d.BeginRetirement(f.ctx, worker, "release-replica"); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("the live worker retired with a held session: %v", err)
	}
	if err := f.s.Release(f.ctx, gateway, pinned.SessionID, "closed", true); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Transition(f.ctx, worker, "release-replica", StateDraining, StateRecycling); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("the released worker started recycling: %v", err)
	}
	f.scale(ScaleReport{})
	if err := d.BeginRetirement(f.ctx, worker, "release-replica"); err != nil {
		t.Fatal(err)
	}
	if err := d.ConfirmStopped(f.ctx, worker, []string{"release-replica"}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := d.ClaimSlot(f.ctx, worker, SlotClaim{ReplicaID: "late", Host: "127.0.0.1"}); ok || !errors.Is(err, ErrNotFound) {
		t.Fatalf("worker opened a fresh slot after release: %t %v", ok, err)
	}
	report, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || report != (ScaleReport{ReleasedOperator: 1}) {
		t.Fatalf("release scale pass: %+v %v", report, err)
	}
	status("cleanup_pending", 0)
	fleet, err := f.s.OrgFleet(f.ctx, f.org)
	if err != nil || fleet.Usage.Allocations != 1 {
		t.Fatalf("quota was freed before provider confirmation: %+v %v", fleet, err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	status("stopped", 0)
	st, err := f.s.PreparedWorkerStatus(f.ctx, id)
	if err != nil || st.TerminatingAt == nil || st.TerminalAt == nil ||
		st.TerminatingAt.Before(request.RequestedAt) || st.TerminalAt.Before(*st.TerminatingAt) {
		t.Fatalf("missing ordered allocator teardown milestones: %+v %v", st, err)
	}
	if got := f.innerCleanup(id); got != "confirmed" {
		t.Fatalf("inner cleanup: %q", got)
	}
	if rows := usageFor(t, f.s, pinned.SessionID); len(rows) != 1 || rows[0].Reason != "closed" {
		t.Fatalf("session did not settle naturally: %+v", rows)
	}
	f.scale(ScaleReport{Allocated: 1})
}

func TestPgOperatorReleaseWaitsForAmbiguousCreate(t *testing.T) {
	f := newPreparedFleet(t)
	f.cfg.MaxAllocations = 1
	f.provider.mode = "ambiguous_created"
	worker, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, f.active(), 2)
	if err != nil || worker.State != AllocUnknown {
		t.Fatalf("expected an unknown create: %+v %v", worker, err)
	}
	if _, err := f.s.RequestPreparedWorkerRelease(f.ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	st, err := f.s.PreparedWorkerStatus(f.ctx, worker.ID)
	if err != nil || st.Phase != "release_requested" {
		t.Fatalf("status before provider observation: %+v %v", st, err)
	}
	report, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || report != (ScaleReport{}) || f.provider.running() != 1 {
		t.Fatalf("unknown worker was replaced or terminated before reconciliation: %+v %v", report, err)
	}
	if report, err := f.alloc.Reconcile(f.ctx); err != nil || report.Adopted != 1 {
		t.Fatalf("expected one authoritative adoption: %+v %v", report, err)
	}
	if _, err := f.s.NewWorkerChallenge(f.ctx, worker.ID, "late"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("draining worker enrolled after adoption: %v", err)
	}
	f.scale(ScaleReport{ReleasedOperator: 1})
	if state(t, f.alloc, worker.ID).State != AllocTerminated || f.provider.creates != 1 {
		t.Fatal("operator release did not settle the adopted allocation")
	}
}
