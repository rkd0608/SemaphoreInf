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

	replacement, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
	if err != nil || replacement.State != replacementPending || replacement.Revision != revision {
		t.Fatalf("replace: %+v %v", replacement, err)
	}
	// Idempotent while pending.
	again, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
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

func TestPgReplaceRequiresNewUniqueCapacityAndScopedApp(t *testing.T) {
	f := newPreparedFleet(t, 3)
	f.cfg.MaxAllocations = 2
	// Fixture specification is immutable; request two workers through a pending replace
	// then turn that existing spare into the second target before either can finish.
	f.scale(ScaleReport{Allocated: 1})
	old := f.open()[f.active()][0]
	f.ready(old, "existing-one")
	f.exec("UPDATE app_replicas SET gateway_path_generation=generation")
	first, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, "", old, false)
	if err != nil || first.App != fleetApp {
		t.Fatalf("omitted selector %+v %v", first, err)
	}
	again, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
	if err != nil || again.ID != first.ID {
		t.Fatal("explicit selector differs", again, err)
	}
	// Current app-scoped keys are read/session scoped. Preserve their deploy refusal.
	scoped, err := f.s.IssueOrgAppReadKey(f.ctx, f.key, f.org, fleetApp, "replace forbidden", []string{OrgReadLogs}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ReplaceOrgWorker(f.ctx, scoped.Token, f.org, "", old, false); !errors.Is(err, ErrForbidden) {
		t.Fatal("read key gained deploy authority", err)
	}
	f.scale(ScaleReport{Allocated: 1})
	ids := f.open()[f.active()]
	second := ids[0]
	if second == old {
		second = ids[1]
	}
	f.ready(second, "existing-two")
	f.exec("UPDATE app_replicas SET gateway_path_generation=generation")
	// Move the request timestamp to after both existing workers, then replace the second too.
	f.exec("UPDATE app_worker_replacements SET requested_at=clock_timestamp() WHERE replacement_id=$1", first.ID)
	if _, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, second, false); err != nil {
		t.Fatal(err)
	}
	if n, err := f.s.ReconcileReplacements(f.ctx); err != nil || n != 0 {
		t.Fatalf("existing capacity spent %d %v", n, err)
	}
	var releases int
	f.s.pool.QueryRow(f.ctx, "SELECT count(*) FROM app_allocations WHERE release_requested_at IS NOT NULL").Scan(&releases)
	if releases != 0 {
		t.Fatal("premature drain")
	}
	if _, err := f.s.ReplaceOrgWorker(f.ctx, scoped.Token, f.org, "foreign", old, false); err == nil {
		t.Fatal("foreign app accepted")
	}
	f.cfg.MaxAllocations = 3
	f.scale(ScaleReport{Allocated: 1})
	var fresh string
	for _, id := range f.open()[f.active()] {
		if id != old && id != second {
			fresh = id
		}
	}
	f.ready(fresh, "fresh-replacement")
	f.exec("UPDATE app_replicas SET gateway_path_generation=generation")
	results := make(chan int, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() { n, err := f.s.ReconcileReplacements(f.ctx); results <- n; errs <- err }()
	}
	total := <-results + <-results
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if total != 1 {
		t.Fatalf("one new allocation satisfied %d replacements", total)
	}
}
