package appdir

import (
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A dedicated worker must boot, enroll and then start the app. The app's startup timeout covers
// only the last step, so a provider's boot and enrollment get their own grace (2026-11-17 W0:
// a 30 s app timeout released every EC2 worker 60 s after create).

// ageWorker moves an allocation's creation back, as if it had been booting that long.
func (x *acceptance) ageWorker(id string, by time.Duration) {
	x.t.Helper()
	x.exec(`UPDATE app_allocations SET created_at=created_at-make_interval(secs => $2::float8) WHERE allocation_id=$1`, id, by.Seconds())
}

// ageDeadRelease moves the newest dead release of the revision back by d, as if time passed.
func (x *acceptance) ageDeadReleases(revision string, by time.Duration) {
	x.t.Helper()
	x.exec(`UPDATE app_allocations SET released_at=released_at-make_interval(secs => $2::float8)
WHERE org_revision_id=$1 AND release_reason='dead'`, revision, by.Seconds())
}

// startFailures returns the worker failures the app's runtime status reports.
func (x *acceptance) startFailures() []DiagnosticFailure {
	x.t.Helper()
	app, err := x.s.OrgAppRuntimeStatus(x.ctx, x.key, x.org, fleetApp)
	if err != nil {
		x.t.Fatal(err)
	}
	var out []DiagnosticFailure
	for _, f := range app.Runtime.RecentFailures {
		if f.Kind == "worker" {
			out = append(out, f)
		}
	}
	return out
}

func TestPgWorkerProvisionGraceKeepsABootingWorker(t *testing.T) {
	x := newAcceptance(t)
	x.cfg.ProvisionGrace = 10 * time.Minute
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	worker := x.only(revA)
	// Past the app's startup bound (30 s + 30 s) but inside the boot and enrollment grace.
	x.ageWorker(worker, 5*time.Minute)
	x.pass(ScaleReport{})
	if open := x.open()[revA]; len(open) != 1 || open[0] != worker {
		t.Fatalf("booting worker released inside its provision grace: %v", open)
	}
	// Past grace plus the app's startup bound, a worker with no replica is dead.
	x.ageWorker(worker, 6*time.Minute)
	x.pass(ScaleReport{ReleasedDead: 1, StartBackoff: 1})
	if got := x.startFailures(); len(got) != 1 || got[0].Reason != "never_ready" ||
		got[0].Allocation != worker || got[0].Revision != revA {
		t.Fatalf("dead worker not reported in runtime status: %+v", got)
	}
}

func TestPgDeadWorkerStartsBackOffAndHalt(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	// The pass that releases a dead worker does not replace it at once.
	kill := func(after ScaleReport) {
		t.Helper()
		x.ageWorker(x.only(revA), 2*time.Minute)
		after.ReleasedDead = 1
		x.pass(after)
	}
	kill(ScaleReport{StartBackoff: 1})
	// The replacement waits for the backoff after a dead start.
	x.pass(ScaleReport{StartBackoff: 1})
	if open := x.open()[revA]; len(open) != 0 {
		t.Fatalf("replacement created inside the backoff: %v", open)
	}
	x.ageDeadReleases(revA, deadStartBackoff(1))
	x.pass(ScaleReport{Allocated: 1})
	kill(ScaleReport{StartBackoff: 1})
	// The backoff doubles with each consecutive dead start.
	x.ageDeadReleases(revA, deadStartBackoff(1))
	x.pass(ScaleReport{StartBackoff: 1})
	x.ageDeadReleases(revA, deadStartBackoff(2))
	x.pass(ScaleReport{Allocated: 1})
	kill(ScaleReport{StartsHalted: 1})
	// After the bound the revision stops starting workers, however long it waits.
	x.ageDeadReleases(revA, time.Hour)
	x.pass(ScaleReport{StartsHalted: 1})
	if open := x.open()[revA]; len(open) != 0 {
		t.Fatalf("worker started after the dead-start bound: %v", open)
	}
	if got := x.startFailures(); len(got) != maxDeadStarts {
		t.Fatalf("runtime status reports %d worker failures, want %d: %+v", len(got), maxDeadStarts, got)
	}
}

func TestPgAReadyWorkerResetsDeadStarts(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	x.ageWorker(x.only(revA), 2*time.Minute)
	x.pass(ScaleReport{ReleasedDead: 1, StartBackoff: 1})
	x.ageDeadReleases(revA, deadStartBackoff(1))
	x.pass(ScaleReport{Allocated: 1})
	// This worker becomes ready, so the earlier dead start no longer delays replacements.
	served := x.only(revA)
	x.serve(served)
	x.exec(`UPDATE app_replicas SET state='failed' WHERE agent_id=$1`, served)
	x.ageWorker(served, 2*time.Minute)
	x.pass(ScaleReport{ReleasedDead: 1, Allocated: 1})
}

func TestDeadStartBackoffDoublesToItsCap(t *testing.T) {
	for _, tc := range []struct {
		dead int
		want time.Duration
	}{{0, 0}, {1, 30 * time.Second}, {2, time.Minute}, {3, 2 * time.Minute}, {20, 10 * time.Minute}} {
		if got := deadStartBackoff(tc.dead); got != tc.want {
			t.Errorf("deadStartBackoff(%d) = %v, want %v", tc.dead, got, tc.want)
		}
	}
}

func TestPgGPUAppWithAWarmFloorDeploysAndStartsItsWorkers(t *testing.T) {
	f := newPreparedFleet(t)
	spec := f.spec
	spec.Name = "gpu"
	spec.GPU = appspec.GPU{Type: "h100", Count: 1}
	spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = 2, 2
	deployed, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, "gpu", f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatalf("GPU organization deploy refused: %v", err)
	}
	f.prepare(deployed.ActiveRevision)
	f.scale(ScaleReport{Allocated: 3}) // the fleet's own echo app keeps its one warm worker
	if open := f.open()[deployed.ActiveRevision]; len(open) != 2 {
		t.Fatalf("GPU app warm floor: %d workers, want 2", len(open))
	}
}

// 2026-11-17 local stack: workers that exit on their own before serving (an enrollment refusal)
// were replaced every pass, about 170 in five minutes, because only workers the controller
// released as dead counted toward the backoff.
func TestPgWorkersThatExitBeforeServingBackOffAndHalt(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	exit := func(after ScaleReport) {
		t.Helper()
		var ref string
		if err := x.s.pool.QueryRow(x.ctx, `SELECT provider_ref FROM app_allocations WHERE allocation_id=$1`, x.only(revA)).Scan(&ref); err != nil {
			t.Fatal(err)
		}
		x.cloud.end(ref)
		x.reconcile()
		x.pass(after)
	}
	exit(ScaleReport{StartBackoff: 1})
	x.ageFailedStarts(revA, deadStartBackoff(1))
	x.pass(ScaleReport{Allocated: 1})
	exit(ScaleReport{StartBackoff: 1})
	x.ageFailedStarts(revA, deadStartBackoff(2))
	x.pass(ScaleReport{Allocated: 1})
	exit(ScaleReport{StartsHalted: 1})
	x.ageFailedStarts(revA, time.Hour)
	x.pass(ScaleReport{StartsHalted: 1})
	got := x.startFailures()
	if len(got) != maxDeadStarts || got[0].Reason != "exited_before_ready" {
		t.Fatalf("runtime status worker failures: %+v", got)
	}
}

// ageFailedStarts moves every failed start of the revision back, as if that much time passed.
func (x *acceptance) ageFailedStarts(revision string, by time.Duration) {
	x.t.Helper()
	x.exec(`UPDATE app_allocations SET released_at=released_at-make_interval(secs => $2::float8),
  updated_at=updated_at-make_interval(secs => $2::float8)
WHERE org_revision_id=$1 AND state IN ('terminating','terminated')`, revision, by.Seconds())
}
