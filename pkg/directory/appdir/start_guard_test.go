package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// The crash-loop guard (ADR-144). 2026-12-16 prod: a vLLM image built for CUDA 13 on CUDA 12
// workers exited during start-up 14+ times and was given two H100s. These tests drive the
// worker's own failure reports, claims and scaler passes against a real Postgres.

const cudaTail = "RuntimeError: The NVIDIA driver on your system is too old (found version 12080)."

// joinWorker joins the allocation's agent as a fresh epoch.
func (f *preparedFleet) joinWorker(allocation string) Member {
	f.t.Helper()
	m, err := f.s.Join(f.ctx, KindAgent, allocation, "127.0.0.1", time.Hour)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

// crash starts a replica on the worker and reports its start-up failure as the worker would.
func (f *preparedFleet) crash(m Member, replica string, phase appcontrol.StartupPhase, reason string) {
	f.t.Helper()
	f.exec(`
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id,org_start_phase)
SELECT $1,x.app,x.spec_sha256,x.allocation_id,$3,'https://127.0.0.1:18443',1,false,'starting',x.org_revision_id,'spec_validation'
FROM app_allocations x WHERE x.allocation_id=$2`, replica, m.ID, m.Epoch)
	if err := f.s.PreparedWorkers().RecordStartupFailure(f.ctx, m, replica, StartupFailureWrite{
		Phase: phase, Reason: reason, Tail: cudaTail,
	}); err != nil {
		f.t.Fatal(err)
	}
}

// startFailed reads the revision's failed start-up from the owner's runtime status.
func (f *preparedFleet) startFailed(app, revision string) *RevisionStartFailure {
	f.t.Helper()
	st, err := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, app)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, r := range st.Runtime.Revisions {
		if r.RevisionID == revision {
			if (r.StartFailed != nil) != (r.Readiness == "start_failed") {
				f.t.Fatalf("readiness %q disagrees with start_failed %+v", r.Readiness, r.StartFailed)
			}
			return r.StartFailed
		}
	}
	return nil
}

// liveWorkers counts the revision's allocations that still hold or may hold a machine.
func (f *preparedFleet) liveWorkers(revision string) int {
	f.t.Helper()
	var n int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*)::int FROM app_allocations
WHERE org_revision_id=$1 AND state IN ('intent','running','unknown')`, revision).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// enrolledBareApp deploys an artifact-free app and returns its revision and a verified worker
// directory, member and claim function, as worker enrollment does.
func (f *preparedFleet) enrolledBareApp(name string) (string, func(id string) (bool, error), func() Member) {
	f.t.Helper()
	spec := f.spec
	spec.Name, spec.Artifacts = name, nil
	view, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, name, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		f.t.Fatal(err)
	}
	allocation, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, name, view.ActiveRevision, 1)
	if err != nil {
		f.t.Fatal(err)
	}
	q, err := f.s.NewWorkerChallenge(f.ctx, allocation.ID, "fixture-public-key")
	if err != nil {
		f.t.Fatal(err)
	}
	route := WorkerRoute{Host: "10.0.0.9", IngressPort: 18443}
	credential, err := f.s.RedeemWorkerChallenge(f.ctx, q, route)
	if err != nil {
		f.t.Fatal(err)
	}
	dir := PreparedWorkerDirectory{Store: f.s, WorkerToken: credential.Token}
	var member Member
	join := func() Member {
		f.t.Helper()
		if member, err = dir.Join(f.ctx, KindAgent, allocation.ID, route.Host, time.Minute); err != nil {
			f.t.Fatal(err)
		}
		input, err := f.s.WorkerArtifactAccess(f.ctx, allocation.ID, credential.Token)
		if err != nil {
			f.t.Fatal(err)
		}
		if err := f.s.MarkWorkerArtifactGrantsIssued(f.ctx, allocation.ID, credential.Token); err != nil {
			f.t.Fatal(err)
		}
		if err := f.s.RecordWorkerArtifactVerification(f.ctx, allocation.ID, credential.Token,
			ArtifactPreparationResult{SpecSHA256: input.SpecSHA256}); err != nil {
			f.t.Fatal(err)
		}
		return member
	}
	claim := func(id string) (bool, error) {
		_, _, claimed, err := dir.ClaimSlot(f.ctx, member, SlotClaim{ReplicaID: id, Host: route.Host, Port: route.IngressPort})
		return claimed, err
	}
	return view.ActiveRevision, claim, join
}

func TestPgCrashLoopGuardRefusesClaimsAndReleasesTheWorker(t *testing.T) {
	f := newPreparedFleet(t)
	revision, claim, join := f.enrolledBareApp("vision")
	m := join()
	for i, id := range []string{"crash-1", "crash-2", "crash-3"} {
		if claimed, err := claim(id); err != nil || !claimed {
			t.Fatalf("claim %d before the bound: %v %v", i+1, claimed, err)
		}
		if f.startFailed("vision", revision) != nil {
			t.Fatalf("revision failed after %d failures", i)
		}
		if err := f.s.PreparedWorkers().RecordStartupFailure(f.ctx, m, id, StartupFailureWrite{
			Phase: appcontrol.StartupApplication, Reason: "process_exited", Tail: cudaTail,
		}); err != nil {
			t.Fatal(err)
		}
		// The worker clears the failed slot for a fresh claim, as its agent does.
		if err := f.s.PreparedWorkers().Transition(f.ctx, m, id, StateFailed, StateRemoved); err != nil {
			t.Fatal(err)
		}
	}
	// The third identical failure fails the revision's start-up: the worker's next claim gets
	// nothing, with no error to retry on.
	if claimed, err := claim("crash-4"); err != nil || claimed {
		t.Fatalf("a failed revision started another replica: %v %v", claimed, err)
	}
	failed := f.startFailed("vision", revision)
	if failed == nil || failed.Message != "revision failed: app exited during start-up 3 times" ||
		failed.Failures != 3 || failed.Phase != string(appcontrol.StartupApplication) || failed.Reason != "process_exited" ||
		failed.ReplicaID != "crash-3" || failed.WindowSeconds != int(DefaultStartGuardPolicy.Window/time.Second) {
		t.Fatalf("status of the failed revision: %+v", failed)
	}
	// The deployment and revision reads say the same, and the latest output is in the log read.
	rev, err := f.s.OrgRevision(f.ctx, f.key, f.org, "vision", revision)
	if err != nil || rev.StartFailed == nil || rev.StartFailed.Message != failed.Message {
		t.Fatalf("revision read: %+v %v", rev.StartFailed, err)
	}
	if log, err := f.s.OrgRevisionStartupLog(f.ctx, f.key, f.org, "vision", revision); err != nil || log.ReplicaID != "crash-3" || log.Tail != cudaTail {
		t.Fatalf("startup log: %+v %v", log, err)
	}
	// The controller allocates nothing more for it and releases its worker; the other app
	// still gets its warm worker in the same pass.
	got, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || got.ReleasedStartFailed != 1 || got.StartFailedHalted != 1 || got.Allocated != 1 {
		t.Fatalf("scale pass: %+v %v", got, err)
	}
	if n := f.liveWorkers(revision); n != 0 {
		t.Fatalf("failed revision keeps %d workers", n)
	}
	if n := f.liveWorkers(f.active()); n != 1 {
		t.Fatalf("the healthy app has %d workers, want 1", n)
	}
	var reason string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT release_reason FROM app_allocations WHERE org_revision_id=$1`, revision).Scan(&reason); err != nil || reason != ReleaseStartFailed {
		t.Fatalf("release reason %q %v", reason, err)
	}
	for range 2 {
		if _, err := f.alloc.Reconcile(f.ctx); err != nil {
			t.Fatal(err)
		}
		got, err := ScaleOnce(f.ctx, f.cfg)
		if err != nil || got.Allocated != 0 || got.StartFailedHalted != 1 {
			t.Fatalf("later pass: %+v %v", got, err)
		}
	}
	if n := f.liveWorkers(revision); n != 0 {
		t.Fatalf("a failed revision got a new machine: %d", n)
	}
	// Deploying the identical release again is the owner's request for another try.
	spec := f.spec
	spec.Name, spec.Artifacts = "vision", nil
	if _, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, "vision", f.specJSON(spec), f.digest(spec), nil, f.proof); err != nil {
		t.Fatal(err)
	}
	if f.startFailed("vision", revision) != nil {
		t.Fatal("redeploy did not lift the failed start-up")
	}
	got, err = ScaleOnce(f.ctx, f.cfg)
	if err != nil || got.Allocated != 1 || got.StartFailedHalted != 0 {
		t.Fatalf("pass after redeploy: %+v %v", got, err)
	}
	if n := f.count(`SELECT count(*)::int FROM app_org_audit WHERE org_id=$1 AND action='deployment.start_retry' AND target=$2`, f.org, revision); n != 1 {
		t.Fatalf("redeploy retry audited %d times", n)
	}
}

func (f *preparedFleet) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.s.pool.QueryRow(f.ctx, sql, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestPgCrashLoopGuardIgnoresTransientAndMixedFailures(t *testing.T) {
	f := newPreparedFleet(t)
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	worker := f.open()[revision][0]
	m := f.joinWorker(worker)
	n := 0
	crash := func(phase appcontrol.StartupPhase, reason string) {
		t.Helper()
		n++
		f.crash(m, "transient-"+strings.Repeat("x", n), phase, reason)
	}
	// Machine, network and provider steps never count, however often they fail.
	for range 3 {
		crash(appcontrol.StartupPull, "phase_failed")
		crash(appcontrol.StartupArtifacts, "phase_failed")
		crash(appcontrol.StartupSecrets, "startup_timeout")
		crash(appcontrol.StartupApplication, "startup_cancelled")
	}
	// Two exits and two timeouts are not three identical failures.
	crash(appcontrol.StartupApplication, "process_exited")
	crash(appcontrol.StartupApplication, "process_exited")
	crash(appcontrol.StartupApplication, "startup_timeout")
	crash(appcontrol.StartupWarmup, "process_exited")
	if failed := f.startFailed(fleetApp, revision); failed != nil {
		t.Fatalf("transient or mixed failures failed the revision: %+v", failed)
	}
	// Failures older than the window no longer count.
	f.exec(`UPDATE app_replicas SET org_start_failed_at=org_start_failed_at-interval '31 minutes' WHERE org_revision_id=$1`, revision)
	crash(appcontrol.StartupApplication, "process_exited")
	if failed := f.startFailed(fleetApp, revision); failed != nil {
		t.Fatalf("old failures counted: %+v", failed)
	}
	got, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || got.StartFailedHalted != 0 || got.ReleasedStartFailed != 0 {
		t.Fatalf("scale pass: %+v %v", got, err)
	}
	// A revision that has served is never failed by the guard, even by identical exits.
	f.ready(worker, "served-"+worker)
	f.exec(`UPDATE app_replicas SET state='removed' WHERE replica_id=$1`, "served-"+worker)
	m = f.joinWorker(worker)
	for range 3 {
		crash(appcontrol.StartupApplication, "process_exited")
	}
	if failed := f.startFailed(fleetApp, revision); failed != nil {
		t.Fatalf("a revision that served was failed: %+v", failed)
	}
	// The policy can turn the guard off.
	f.s.SetStartGuardPolicy(StartGuardPolicy{})
	if p, err := StartGuardPolicyFromEnv(func(k string) string {
		return map[string]string{"SEMA_START_GUARD_FAILURES": "5", "SEMA_START_GUARD_WINDOW": "10m"}[k]
	}); err != nil || p != (StartGuardPolicy{Failures: 5, Window: 10 * time.Minute}) {
		t.Fatalf("policy from env: %+v %v", p, err)
	}
}

func TestPgCrashLoopGuardKeepsTheServingRevisionAndANewRevisionStartsAfresh(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	replicaA := x.serve(x.only(revA))
	x.exec(`UPDATE app_replicas SET held=1 WHERE replica_id=$1`, replicaA)

	opB := x.stage("b")
	x.pass(ScaleReport{CandidateAllocated: 1})
	candidate := x.only(opB.RevisionID)
	m := x.joinWorker(candidate)
	for i := range 3 {
		x.crash(m, "b-crash-"+string(rune('1'+i)), appcontrol.StartupApplication, "process_exited")
	}
	if x.startFailed(fleetApp, opB.RevisionID) == nil {
		t.Fatal("the crash-looping candidate was not failed")
	}
	if op, err := x.s.OrgDeployment(x.ctx, x.key, x.org, fleetApp, opB.ID); err != nil || op.StartFailed == nil || op.State != "staged" {
		t.Fatalf("deployment read: %+v %v", op, err)
	}
	if list, err := x.s.OrgDeployments(x.ctx, x.key, x.org, fleetApp); err != nil || len(list) == 0 || list[0].ID != opB.ID || list[0].StartFailed == nil {
		t.Fatalf("deployment list: %+v %v", list, err)
	}
	// Its worker is released and no new one starts; the active revision keeps its worker,
	// its ready replica and its session.
	x.pass(ScaleReport{ReleasedStartFailed: 1, StartFailedHalted: 1})
	x.pass(ScaleReport{StartFailedHalted: 1})
	if open := x.open(); len(open[opB.RevisionID]) != 0 || len(open[revA]) != 1 {
		t.Fatalf("after the guard: %v", open)
	}
	var state string
	var held int
	if err := x.s.pool.QueryRow(x.ctx, `SELECT state,held FROM app_replicas WHERE replica_id=$1`, replicaA).Scan(&state, &held); err != nil || state != "ready" || held != 1 {
		t.Fatalf("serving replica disturbed: %s %d %v", state, held, err)
	}
	if x.startFailed(fleetApp, revA) != nil {
		t.Fatal("the serving revision was marked failed")
	}
	// A fresh stage is a new revision with no failures: it gets a surge worker at once.
	opC := x.stage("c")
	x.pass(ScaleReport{CandidateAllocated: 1})
	if x.startFailed(fleetApp, opC.RevisionID) != nil || len(x.open()[opC.RevisionID]) != 1 {
		t.Fatalf("new revision inherited the failed start-up: %v", x.open())
	}
	// Once one of its replicas becomes ready, a failed mark could never stand.
	x.serve(x.only(opC.RevisionID))
	if !x.promote(opC) {
		t.Fatal("the fresh candidate was not promoted")
	}
}

func TestPgCrashLoopGuardIsScopedToItsOrganization(t *testing.T) {
	f := newPreparedFleet(t)
	// A second organization deploys an app with the same name and crash-loops it.
	key, _, err := f.s.IssueLocalIdentity(f.ctx, "other-owner", "other-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.s.CreateOrganization(f.ctx, key, "other")
	if err != nil {
		t.Fatal(err)
	}
	otherRev := f.deployPreparedApp(key, other.ID, fleetApp+"-b", "")
	f.scale(ScaleReport{Allocated: 2})
	otherWorker := f.open()[otherRev][0]
	m := f.joinWorker(otherWorker)
	for i := range 3 {
		f.crash(m, "other-crash-"+string(rune('1'+i)), appcontrol.StartupApplication, "process_exited")
	}
	// The other organization sees its failure; this one sees nothing of it, and its own
	// revision keeps its worker.
	if st, err := f.s.OrgAppRuntimeStatus(f.ctx, key, other.ID, fleetApp+"-b"); err != nil || st.Runtime.Revisions[0].StartFailed == nil {
		t.Fatalf("owner status: %+v %v", st.Runtime, err)
	}
	if _, err := f.s.OrgRevision(f.ctx, f.key, f.org, fleetApp+"-b", otherRev); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign revision read: %v", err)
	}
	got, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || got.ReleasedStartFailed != 1 || got.Allocated != 0 {
		t.Fatalf("scale pass: %+v %v", got, err)
	}
	if f.liveWorkers(f.active()) != 1 || f.startFailed(fleetApp, f.active()) != nil {
		t.Fatal("one organization's crash loop touched another's revision")
	}
	// A guard row can only ever name the revision's own organization and app.
	if n := f.count(`SELECT count(*)::int FROM app_revision_start_guards g JOIN app_org_revisions v ON v.revision_id=g.revision_id
WHERE g.org_id<>v.org_id OR g.app<>v.app`); n != 0 {
		t.Fatalf("%d guard rows disagree with their revision", n)
	}
}

// The fleet controller is the production path (RunFleet): a marked revision gets no worker on
// any placement and its workers are released, pass after pass, even with the guard's policy
// turned off in this process. Lifting the mark lets it start again.
func TestPgCrashLoopGuardHoldsOnTheFleetPath(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	f.scaling(2, 4)
	revision := f.active()
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 2 {
		t.Fatalf("first pass: %+v %v", report, err)
	}
	f.exec(`INSERT INTO app_revision_start_guards (revision_id,org_id,app,phase,reason,failures,window_s,replica_id)
SELECT revision_id,org_id,app,'application_startup','process_exited',3,1800,'crash-3' FROM app_org_revisions WHERE revision_id=$1`, revision)
	f.s.SetStartGuardPolicy(StartGuardPolicy{}) // off: only new marks stop
	launched := f.cheap.launched() + f.dear.launched()
	released := 0
	for pass := 0; pass < 3; pass++ {
		report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
		if err != nil || report.Allocated != 0 || report.StartFailedHalted == 0 {
			t.Fatalf("pass %d with the revision marked: %+v %v", pass, report, err)
		}
		released += report.ReleasedStartFailed
	}
	if got := f.cheap.launched() + f.dear.launched(); got != launched || released != 2 {
		t.Fatalf("a marked revision churned workers: launched %d->%d, released %d", launched, got, released)
	}
	f.exec(`UPDATE app_revision_start_guards SET cleared_at=clock_timestamp(),clear_cause='redeploy' WHERE revision_id=$1`, revision)
	if report, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil || report.Allocated == 0 {
		t.Fatalf("a cleared revision did not start again: %+v %v", report, err)
	}
}
