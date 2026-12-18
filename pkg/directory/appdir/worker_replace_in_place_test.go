package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func (f *preparedFleet) releaseRequested(worker string) bool {
	f.t.Helper()
	var requested *time.Time
	if err := f.s.pool.QueryRow(f.ctx, `SELECT release_requested_at FROM app_allocations WHERE allocation_id=$1`, worker).Scan(&requested); err != nil {
		f.t.Fatal(err)
	}
	return requested != nil
}

// With scaling.max_replicas 1 there is never room for a surge worker. A serving worker is
// replaced in place, the reply says to expect a gap, and the scaler allocates the new worker.
func TestPgReplaceAtMaxReplicasOneDrainsFirstAndSaysSo(t *testing.T) {
	f := newPreparedFleet(t, 1)
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	old := f.open()[revision][0]
	f.ready(old, "only-replica")

	// Without confirmation the gap is refused and nothing is drained.
	if _, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false); !errors.Is(err, ErrReplaceGapUnconfirmed) {
		t.Fatalf("unconfirmed gap: %v", err)
	}
	if f.releaseRequested(old) {
		t.Fatal("an unconfirmed gap drained the serving worker")
	}
	got, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, true)
	if err != nil || got.Mode != replaceInPlace || got.State != replacementDone || got.DoneAt == nil || !strings.Contains(got.Notice, "gap") {
		t.Fatalf("replace: %+v %v", got, err)
	}
	if !f.releaseRequested(old) {
		t.Fatal("old worker not drained")
	}
	// Retire, then allocate: the first pass releases the drained worker, the next starts one.
	f.scale(ScaleReport{ReleasedOperator: 1, NoCapacity: 1})
	f.scale(ScaleReport{Allocated: 1})
	ids := f.open()[revision]
	if len(ids) != 1 || ids[0] == old {
		t.Fatalf("no new worker allocated: %v", ids)
	}
	read, err := f.s.OrgWorkerReplacement(f.ctx, f.key, f.org, fleetApp, old)
	if err != nil || read.Mode != replaceInPlace || read.State != replacementDone {
		t.Fatalf("read back: %+v %v", read, err)
	}
}

// A worker serving no ready replica (a crash-looping start) is retired at once even when a
// surge would fit: there is nothing to keep serving.
func TestPgReplaceOfAnUnreadyWorkerIsInPlace(t *testing.T) {
	f := newPreparedFleet(t, 3)
	f.scale(ScaleReport{Allocated: 1})
	old := f.open()[f.active()][0]
	got, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
	if err != nil || got.Mode != replaceInPlace || got.State != replacementDone || strings.Contains(got.Notice, "gap") {
		t.Fatalf("replace: %+v %v", got, err)
	}
	if !f.releaseRequested(old) {
		t.Fatal("unready worker kept")
	}
}

// A replacement already stuck pending (recorded before in-place replacement existed) is
// finished by the controller's reconcile pass instead of waiting forever.
func TestPgStuckPendingReplacementFinishesInPlace(t *testing.T) {
	f := newPreparedFleet(t, 1)
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	old := f.open()[revision][0]
	f.ready(old, "stuck-replica")
	f.exec(`INSERT INTO app_worker_replacements (replacement_id, org_id, app, revision_id, worker_id)
VALUES ('rpl_stuck',$1,$2,$3,$4)`, f.org, fleetApp, revision, old)
	f.scale(ScaleReport{})
	if n, err := f.s.ReconcileReplacements(f.ctx); err != nil || n != 1 {
		t.Fatalf("reconcile: %d %v", n, err)
	}
	if !f.releaseRequested(old) {
		t.Fatal("stuck replacement still holds the worker")
	}
	if n, err := f.s.ReconcileReplacements(f.ctx); err != nil || n != 0 {
		t.Fatalf("repeat reconcile: %d %v", n, err)
	}
}

// A replacement of a serving worker left pending long ago (for example before in-place
// replacement existed) is not drained by the controller on its own: that would cut service
// unasked. Repeating the request applies it in place, with the gap notice.
func TestPgStaleReplacementOfAServingWorkerWaitsForTheOperator(t *testing.T) {
	f := newPreparedFleet(t, 1)
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	old := f.open()[revision][0]
	f.ready(old, "serving-replica")
	f.exec(`INSERT INTO app_worker_replacements (replacement_id, org_id, app, revision_id, worker_id, requested_at)
VALUES ('rpl_old',$1,$2,$3,$4,now()-interval '2 hours')`, f.org, fleetApp, revision, old)
	f.exec(`UPDATE app_allocations SET created_at=now()-interval '3 hours' WHERE allocation_id=$1`, old)
	if n, err := f.s.ReconcileReplacements(f.ctx); err != nil || n != 0 {
		t.Fatalf("reconcile: %d %v", n, err)
	}
	if f.releaseRequested(old) {
		t.Fatal("a stale request drained a serving worker unasked")
	}
	if _, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false); !errors.Is(err, ErrReplaceGapUnconfirmed) {
		t.Fatalf("unconfirmed repeat: %v", err)
	}
	got, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, true)
	if err != nil || got.ID != "rpl_old" || got.Mode != replaceInPlace || got.State != replacementDone || !strings.Contains(got.Notice, "gap") {
		t.Fatalf("repeat: %+v %v", got, err)
	}
	if !f.releaseRequested(old) {
		t.Fatal("repeated request did not drain")
	}
}

// Repeating a replace while its surge worker is still starting keeps the surge: the starting
// worker does not count against the room the original request had.
func TestPgRepeatedReplaceKeepsAStartingSurge(t *testing.T) {
	f := newPreparedFleet(t, 2)
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	old := f.open()[revision][0]
	f.ready(old, "serving-replica")
	first, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
	if err != nil || first.Mode != replaceSurge || first.State != replacementPending {
		t.Fatalf("replace: %+v %v", first, err)
	}
	f.scale(ScaleReport{Allocated: 1})
	if n := len(f.open()[revision]); n != 2 {
		t.Fatalf("surge worker not started: %d workers", n)
	}
	again, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
	if err != nil || again.ID != first.ID || again.Mode != replaceSurge || again.State != replacementPending {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	if f.releaseRequested(old) {
		t.Fatal("repeat drained the serving worker before its surge was ready")
	}
}

// A worker whose replica is still starting is about to serve: replacing it surges instead of
// draining it in place, so a rollout or scale-up does not lose the worker it is waiting for.
func TestPgReplaceOfAStartingWorkerSurges(t *testing.T) {
	f := newPreparedFleet(t, 3)
	f.scale(ScaleReport{Allocated: 1})
	old := f.open()[f.active()][0]
	f.startingReplica(old, "starting-replica")
	got, err := f.s.ReplaceOrgWorker(f.ctx, f.key, f.org, fleetApp, old, false)
	if err != nil || got.Mode != replaceSurge || got.State != replacementPending {
		t.Fatalf("replace: %+v %v", got, err)
	}
	if f.releaseRequested(old) {
		t.Fatal("a starting worker was drained in place")
	}
}
