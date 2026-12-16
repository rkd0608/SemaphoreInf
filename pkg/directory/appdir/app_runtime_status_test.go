package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestPgAppRuntimeStatusShowsPreparationSlotsAndCleanup(t *testing.T) {
	f := newPreparedFleet(t)
	candidate := f.stage("runtime-candidate")
	// Staged, listed and read deployments name their revision's exact image.
	if !strings.Contains(candidate.Image, "@sha256:") {
		t.Fatalf("staged deployment image %q", candidate.Image)
	}
	listed, err := f.s.OrgDeployments(f.ctx, f.key, f.org, fleetApp)
	if err != nil || len(listed) == 0 {
		t.Fatalf("deployments: %v %v", listed, err)
	}
	for _, op := range listed {
		if !strings.Contains(op.Image, "@sha256:") {
			t.Fatalf("listed deployment %s image %q", op.ID, op.Image)
		}
	}
	if read, err := f.s.OrgDeployment(f.ctx, f.key, f.org, fleetApp, candidate.ID); err != nil || read.Image != candidate.Image {
		t.Fatalf("read deployment image %q, want %q (%v)", read.Image, candidate.Image, err)
	}
	f.exec("UPDATE app_org_artifact_preparation SET prepared_at=NULL WHERE revision_id=$1", candidate.RevisionID)
	readKey, err := f.s.IssueOrgServiceKey(f.ctx, f.key, f.org, "runtime-reader", []string{OrgReadApps}, 60)
	if err != nil {
		t.Fatal(err)
	}
	read := func() OrgApp {
		t.Helper()
		app, err := f.s.OrgAppRuntimeStatus(f.ctx, readKey.Token, f.org, fleetApp)
		if err != nil || app.Runtime == nil || len(app.Runtime.Revisions) != 2 {
			t.Fatalf("runtime status: %+v %v", app, err)
		}
		return app
	}
	if st := read(); st.Runtime.Revisions[1].Preparation != "preparing" ||
		st.Runtime.Revisions[0].Preparation != "prepared" || st.ActiveRevision == st.DesiredRevision {
		t.Fatalf("expected preparing candidate beside prepared active revision: %+v", st.Runtime.Revisions)
	}
	f.exec("UPDATE app_org_artifact_preparation SET prepared_at=now() WHERE revision_id=$1", candidate.RevisionID)
	f.scale(ScaleReport{Allocated: 1, CandidateAllocated: 1})
	allocation := f.open()[f.active()][0]
	f.ready(allocation, "active")
	if st := read(); st.AvailableSlots != 0 || st.TrafficPhase != "warming" ||
		st.Runtime.Replicas[0].Phase != "gateway_probe_pending" || st.Runtime.Revisions[0].Readiness != "gateway_probe_pending" {
		t.Fatalf("unprobed replica counted as available: %+v %+v", st, st.Runtime)
	}
	f.exec("UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id='active'")
	badWorker := f.ready(f.open()[candidate.RevisionID][0], "failed-candidate")
	f.exec("UPDATE app_replicas SET state='starting' WHERE replica_id='failed-candidate'")
	if err := f.s.PreparedWorkers().RecordStartupFailure(f.ctx, badWorker, "failed-candidate", StartupFailureWrite{
		Phase: appcontrol.StartupPull, Reason: "phase_failed", Tail: "not part of the status view",
	}); err != nil {
		t.Fatal(err)
	}
	st := read()
	if st.AvailableSlots != 1 || st.Runtime.Revisions[0].Readiness != "ready" || len(st.Runtime.RecentFailures) != 1 {
		t.Fatalf("status should report a live slot and the failed candidate: %+v %+v", st, st.Runtime)
	}
	// The serving spec is summarized, and every replica on a worker carries its launch time:
	// the allocation's created_at, as the console's worker list reports it.
	if st.Spec == nil || st.Spec.Protocol == "" || st.Spec.SessionsPerReplica < 1 || st.Spec.MaxReplicas < 1 {
		t.Fatalf("spec summary: %+v", st.Spec)
	}
	for _, replica := range st.Runtime.Replicas {
		var created time.Time
		if err := f.s.pool.QueryRow(f.ctx, "SELECT created_at FROM app_allocations WHERE allocation_id=$1", replica.AllocationID).Scan(&created); err != nil {
			t.Fatal(err)
		}
		if replica.AllocationID == "" || replica.LaunchedAt == nil || !replica.LaunchedAt.Equal(created) {
			t.Fatalf("replica %s launched_at %v, allocation created %v", replica.ReplicaID, replica.LaunchedAt, created)
		}
	}
	page, err := f.s.OrgApps(f.ctx, readKey.Token, f.org, "")
	if err != nil || len(page.Apps) != 1 || page.Apps[0].Spec == nil || *page.Apps[0].Spec != *st.Spec {
		t.Fatalf("app list spec summary: %+v %v", page, err)
	}
	failure := st.Runtime.RecentFailures[0]
	if failure.Revision != candidate.RevisionID || failure.Reason != "phase_failed" || failure.Output != "" {
		t.Fatalf("incorrect safe failure metadata: %+v", failure)
	}
	if _, err := f.s.OrgAppRuntimeStatus(f.ctx, readKey.Token, "org_foreign", fleetApp); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign organization runtime read was not refused: %v", err)
	}

	if _, err := f.s.RequestPreparedWorkerRelease(f.ctx, allocation); err != nil {
		t.Fatal(err)
	}
	st = read()
	var draining bool
	for _, a := range st.Runtime.Allocations {
		draining = draining || (a.AllocationID == allocation && a.Phase == "draining" && a.ReleaseRequestedAt != nil)
	}
	if st.AvailableSlots != 0 || !draining {
		t.Fatalf("release should remove slots and expose drain: %+v %+v", st, st.Runtime)
	}
	f.exec("UPDATE app_replicas SET state='removed',stop_confirmed=true WHERE replica_id='active'")
	if err := f.alloc.Release(f.ctx, allocation); err != nil {
		t.Fatal(err)
	}
	st = read()
	if st.Runtime.CleanupPendingAllocations != 1 || st.Runtime.Allocations[0].AllocationID != allocation ||
		st.Runtime.Allocations[0].Phase != "cleanup_pending" {
		t.Fatalf("provider cleanup disappeared when the replica stopped: %+v", st.Runtime)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	st = read()
	if st.Runtime.CleanupPendingAllocations != 0 || len(st.Runtime.Allocations) != 1 {
		t.Fatalf("confirmed release should clear cleanup: %+v", st.Runtime)
	}
}
