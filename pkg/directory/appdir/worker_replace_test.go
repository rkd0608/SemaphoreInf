package appdir

import (
	"errors"
	"testing"
	"time"
)

// P22-C1 (ADR-110): drain stops admissions and ends after the last session; replace starts the
// new worker before the old one drains. Both are organization-authorized and audited.
func TestPgDrainOrgWorkerEndsAfterTheLastSession(t *testing.T) {
	f := newPreparedFleet(t)
	f.cfg.MaxAllocations = 1
	f.scale(ScaleReport{Allocated: 1})
	id := f.open()[f.active()][0]
	f.ready(id, "drain-replica")
	f.exec("UPDATE app_replicas SET capacity=2,gateway_path_generation=generation WHERE replica_id='drain-replica'")
	gateway, err := f.s.Join(f.ctx, KindGateway, "drain-gateway", "127.0.0.1", time.Minute)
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

	receipt, err := f.s.DrainOrgWorker(f.ctx, f.key, f.org, fleetApp, id)
	if err != nil || receipt.RequestedAt.IsZero() || receipt.Allocation != id {
		t.Fatalf("drain: %+v %v", receipt, err)
	}
	// The spare slot is not admitted into while draining.
	if _, err := f.s.Admit(f.ctx, gateway, f.org, fleetApp, f.digest(f.spec)); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("draining worker admitted a new session: %v", err)
	}
	// Idempotent: a second drain keeps the first receipt.
	again, err := f.s.DrainOrgWorker(f.ctx, f.key, f.org, fleetApp, id)
	if err != nil || !again.RequestedAt.Equal(receipt.RequestedAt) {
		t.Fatalf("repeat drain: %+v %v", again, err)
	}
	var state, reason string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT r.state, a.release_reason FROM app_replicas r
JOIN app_allocations a ON a.allocation_id=r.agent_id WHERE r.replica_id='drain-replica'`).Scan(&state, &reason); err != nil ||
		state != "draining" || reason != ReleaseOperator {
		t.Fatalf("replica %s reason %s: %v", state, reason, err)
	}
	// A viewer cannot drain another app's worker.
	viewerSubject := "drain-viewer"
	viewer, _, err := f.s.IssueLocalIdentity(f.ctx, viewerSubject, "drain-viewer@example.test")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO app_org_members (org_id,subject,role) VALUES ($1,$2,'viewer')`, f.org, viewerSubject)
	if _, err := f.s.DrainOrgWorker(f.ctx, viewer, f.org, fleetApp, id); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer drain: %v", err)
	}

	// The worker ends only after the last session does.
	if err := f.s.Release(f.ctx, gateway, pinned.SessionID, "closed", true); err != nil {
		t.Fatal(err)
	}
	f.alloc = newAllocator(t, f.s, f.provider)
	f.cfg.Allocator = f.alloc
	if report, err := ScaleOnce(f.ctx, f.cfg); err != nil || report.ReleasedOperator != 1 {
		t.Fatalf("release pass after drain: %+v %v", report, err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	st, err := f.s.PreparedWorkerStatus(f.ctx, id)
	if err != nil || st.Phase != "stopped" {
		t.Fatalf("worker after drain: %+v %v", st, err)
	}
	var audits int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_org_audit
WHERE org_id=$1 AND action='worker.release_requested' AND target=$2`, f.org, id).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit rows %d: %v", audits, err)
	}
}

func TestPgReplaceStartsTheNewWorkerBeforeDrainingTheOld(t *testing.T) {
	f := newPreparedFleet(t)
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	old := f.open()[revision][0]
	f.ready(old, "old-replica")
	f.exec("UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id='old-replica'")

	replacement, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old)
	if err != nil || replacement.State != replacementPending || replacement.Revision != revision {
		t.Fatalf("replace: %+v %v", replacement, err)
	}
	// Idempotent while pending.
	again, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old)
	if err != nil || again.ID != replacement.ID {
		t.Fatalf("repeat replace: %+v %v", again, err)
	}

	// The pending replace adds one to desired capacity, so the scaler starts a second worker.
	f.scale(ScaleReport{Allocated: 1})
	ids := f.open()[revision]
	if len(ids) != 2 {
		t.Fatalf("open workers %v", ids)
	}
	newID := ids[0]
	if newID == old {
		newID = ids[1]
	}
	if replaced, err := f.s.ReconcileReplacements(f.ctx); err != nil || replaced != 0 {
		t.Fatalf("drained before the replacement was ready: %d %v", replaced, err)
	}
	var requested *time.Time
	if err := f.s.pool.QueryRow(f.ctx, `SELECT release_requested_at FROM app_allocations WHERE allocation_id=$1`, old).
		Scan(&requested); err != nil || requested != nil {
		t.Fatalf("old worker released early: %v %v", requested, err)
	}

	// Once the new worker is admittable the old one drains; the replacement is closed.
	f.ready(newID, "new-replica")
	f.exec("UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id='new-replica'")
	if replaced, err := f.s.ReconcileReplacements(f.ctx); err != nil || replaced != 1 {
		t.Fatalf("reconcile: %d %v", replaced, err)
	}
	if err := f.s.pool.QueryRow(f.ctx, `SELECT release_requested_at FROM app_allocations WHERE allocation_id=$1`, old).
		Scan(&requested); err != nil || requested == nil {
		t.Fatalf("old worker not drained: %v %v", requested, err)
	}
	var state string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT state FROM app_worker_replacements WHERE replacement_id=$1`, replacement.ID).
		Scan(&state); err != nil || state != replacementDone {
		t.Fatalf("replacement state %s: %v", state, err)
	}
	got, err := f.s.OrgWorkerReplacement(f.ctx, f.key, f.org, fleetApp, old)
	if err != nil || got.ID != replacement.ID || got.State != replacementDone || got.DoneAt == nil {
		t.Fatalf("read replacement: %+v %v", got, err)
	}
	// The scaler does not drain again or start another worker for the closed replacement.
	if replaced, err := f.s.ReconcileReplacements(f.ctx); err != nil || replaced != 0 {
		t.Fatalf("repeat reconcile: %d %v", replaced, err)
	}
}
