package appdir

import (
	"context"
	"errors"
	"testing"
	"time"
)

// CORE-05e acceptance: dedicated-worker fleet scenarios with injected provider faults. Every
// pass is followed by a check of the four acceptance invariants: no duplicate allocation, no
// oversubscription, no premature release and no stale promotion.

// preparedCloud adds revision-bound creates to the phased cloud fake, which pages, lags,
// reports phases and profiles, supports inspection and owns children.
type preparedCloud struct {
	*phasedFake
	createsByID map[string]int
	revisions   map[string]string
}

func (c *preparedCloud) PreparedWorkerCapabilities() PreparedWorkerCapabilities {
	return (&preparedFake{}).PreparedWorkerCapabilities()
}

func (c *preparedCloud) CreatePreparedRevision(ctx context.Context, req CreateRequest) (CreateResult, error) {
	c.mu.Lock()
	c.createsByID[req.AllocationID]++
	c.revisions[req.AllocationID] = req.Revision
	c.mu.Unlock()
	return c.Create(ctx, req)
}

type acceptance struct {
	*preparedFleet
	cloud *preparedCloud
}

func newAcceptance(t *testing.T) *acceptance {
	t.Helper()
	cloud := &preparedCloud{phasedFake: newPhasedFake(), createsByID: map[string]int{}, revisions: map[string]string{}}
	cloud.pageSize = 3
	return &acceptance{preparedFleet: newPreparedFleetWith(t, cloud), cloud: cloud}
}

// pass runs one scaler pass and requires its report, then reconciles, lets the provider
// finish any shutdown it started, reconciles again and checks every invariant.
func (x *acceptance) pass(want ScaleReport) {
	x.t.Helper()
	got, err := ScaleOnce(x.ctx, x.cfg)
	if err != nil || got != want {
		x.t.Fatalf("scale pass: got %+v %v, want %+v", got, err, want)
	}
	x.settle()
}

// settle reconciles, completes provider shutdowns and reconciles again, checking invariants.
func (x *acceptance) settle() {
	x.t.Helper()
	x.reconcile()
	x.cloud.settleAll()
	x.reconcile()
}

func (x *acceptance) reconcile() ReconcileReport {
	x.t.Helper()
	r, err := x.alloc.Reconcile(x.ctx)
	if err != nil {
		x.t.Fatalf("reconcile: %+v %v", r, err)
	}
	x.invariants()
	return r
}

func (x *acceptance) count(sql string, args ...any) int {
	x.t.Helper()
	var n int
	if err := x.s.pool.QueryRow(x.ctx, sql, args...).Scan(&n); err != nil {
		x.t.Fatal(err)
	}
	return n
}

// invariants checks the four acceptance invariants against the ledger and the provider.
func (x *acceptance) invariants() {
	t := x.t
	t.Helper()
	// No duplicate allocation: one create per allocation, one live owner per provider resource.
	x.cloud.mu.Lock()
	for id, n := range x.cloud.createsByID {
		if n != 1 {
			x.cloud.mu.Unlock()
			t.Fatalf("duplicate allocation: %s was created %d times", id, n)
		}
	}
	x.cloud.mu.Unlock()
	if n := x.count(`SELECT count(*) FROM (SELECT provider_ref FROM app_allocations WHERE provider_ref IS NOT NULL
  AND state IN ('running','terminating') GROUP BY provider_ref HAVING count(*)>1) d`); n != 0 {
		t.Fatalf("duplicate allocation: %d provider resources have two live owners", n)
	}
	// No oversubscription: app, revision, candidate, cluster and session-capacity bounds.
	live := `state IN ('intent','running','unknown','terminating') AND NOT orphan`
	maxReplicas := x.spec.Scaling.MaxReplicas
	if n := x.count(`SELECT count(*) FROM app_allocations WHERE `+live+` AND app=$1`, fleetApp); n > maxReplicas+1 {
		t.Fatalf("oversubscription: %d live allocations for the app, bound %d", n, maxReplicas+1)
	}
	if n := x.count(`SELECT count(*) FROM app_allocations WHERE state IN ('intent','running','unknown','terminating')`); n > x.cfg.MaxAllocations {
		t.Fatalf("oversubscription: %d live allocations in the cluster, cap %d", n, x.cfg.MaxAllocations)
	}
	if n := x.count(`SELECT count(*) FROM app_allocations x JOIN app_org_revision_state s ON s.org_id=x.org_id AND s.app=x.app
WHERE x.` + live + ` AND x.org_revision_id=s.active_revision_id`); n > maxReplicas {
		t.Fatalf("oversubscription: %d live allocations on the active revision, bound %d", n, maxReplicas)
	}
	if n := x.count(`SELECT count(*) FROM app_allocations x JOIN app_org_revision_state s ON s.org_id=x.org_id AND s.app=x.app
WHERE x.` + live + ` AND x.org_revision_id=s.desired_revision_id AND s.desired_revision_id<>s.active_revision_id`); n > 1 {
		t.Fatalf("oversubscription: %d surge workers for one candidate", n)
	}
	if n := x.count(`SELECT count(*) FROM app_replicas WHERE held>capacity OR held<0`); n != 0 {
		t.Fatalf("oversubscription: %d replicas hold more sessions than their capacity", n)
	}
	if n := x.count(`SELECT count(*) FROM (SELECT agent_id FROM app_replicas WHERE state IN ('starting','ready','draining','recycling')
  GROUP BY agent_id HAVING count(*)>1) d`); n != 0 {
		t.Fatalf("oversubscription: %d workers run more than one replica", n)
	}
	if fleet, err := x.s.OrgFleet(x.ctx, x.org); err != nil {
		t.Fatal(err)
	} else if l := fleet.Limits; l.MaxAllocations > 0 && fleet.Usage.Allocations > l.MaxAllocations {
		t.Fatalf("oversubscription: organization holds %d allocations, limit %d", fleet.Usage.Allocations, l.MaxAllocations)
	}
	x.noPrematureRelease()
}

// noPrematureRelease requires that a settled allocation has nothing left running or owned,
// and that every live provider resource has a ledger owner with a cleanup path.
func (x *acceptance) noPrematureRelease() {
	t := x.t
	t.Helper()
	rows, err := x.s.pool.Query(x.ctx, `SELECT allocation_id,state,COALESCE(provider_ref,''),orphan FROM app_allocations`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		state, ref string
		orphan     bool
	}
	ledger := map[string]row{}
	owned := map[string]bool{}
	for rows.Next() {
		var id string
		var r row
		if err := rows.Scan(&id, &r.state, &r.ref, &r.orphan); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		ledger[id] = r
		if r.ref != "" && (r.state == AllocRunning || r.state == AllocTerminating) {
			owned[r.ref] = true
		}
	}
	rows.Close()
	x.cloud.mu.Lock()
	defer x.cloud.mu.Unlock()
	for ref, res := range x.cloud.resources {
		if res.Phase == PhaseTerminal {
			continue
		}
		r := ledger[res.AllocationID]
		if !owned[ref] && r.state != AllocIntent && r.state != AllocUnknown {
			t.Fatalf("premature release: live resource %s (tag %s, row %q) has no owner", ref, res.AllocationID, r.state)
		}
	}
	for id, r := range ledger {
		if r.orphan || (r.state != AllocTerminated && r.state != AllocAbsent) {
			continue
		}
		for ref, res := range x.cloud.resources {
			if res.AllocationID == id && res.Phase != PhaseTerminal && !owned[ref] {
				t.Fatalf("premature release: %s is %s while its resource %s is %s", id, r.state, ref, res.Phase)
			}
		}
		for _, c := range x.cloud.children {
			if c.allocation == id && !c.Gone && !owned[c.owner] {
				t.Fatalf("premature release: %s is %s while its %s %s remains", id, r.state, c.Kind, c.Ref)
			}
		}
	}
}

// promote attempts the promotion and requires that it succeeds exactly when the candidate has
// a ready replica, probed at its generation, on a running allocation with a live worker.
func (x *acceptance) promote(op OrgDeployment) bool {
	x.t.Helper()
	ready := x.count(`SELECT count(*) FROM app_replicas r
JOIN app_allocations a ON a.allocation_id=r.agent_id AND a.state='running'
JOIN app_members m ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch AND m.expires_at>now()
WHERE r.org_revision_id=$1 AND r.state='ready' AND r.gateway_path_generation=r.generation`, op.RevisionID) > 0
	_, err := x.s.PromoteOrgDeployment(x.ctx, x.key, x.org, fleetApp, op.ID)
	switch {
	case ready && err != nil:
		x.t.Fatalf("a ready, probed candidate was not promoted: %v", err)
	case !ready && err == nil:
		x.t.Fatal("stale promotion: a candidate without a ready, probed replica was promoted")
	case !ready && !errors.Is(err, ErrCandidateUnready):
		x.t.Fatalf("unready candidate refused with %v", err)
	}
	x.invariants()
	return err == nil
}

// serve readies the allocation's worker replica and records its gateway-path probe.
func (x *acceptance) serve(allocation string) string {
	x.t.Helper()
	replica := "replica-" + allocation
	x.ready(allocation, replica)
	x.exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id=$1`, replica)
	return replica
}

func (x *acceptance) only(revision string) string {
	x.t.Helper()
	ids := x.open()[revision]
	if len(ids) != 1 {
		x.t.Fatalf("revision %s has live allocations %v, want one", revision, ids)
	}
	return ids[0]
}

func (x *acceptance) waiters(n int) {
	x.t.Helper()
	gateway, err := x.s.Join(x.ctx, KindGateway, "acceptance-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		x.t.Fatal(err)
	}
	for range n {
		if _, err := x.s.AddWaiter(x.ctx, gateway, fleetApp, time.Minute); err != nil {
			x.t.Fatal(err)
		}
	}
}

func TestPgAcceptanceFailedCandidateAndRollbackOnDedicatedWorkers(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	replicaA := x.serve(x.only(revA))
	x.exec(`UPDATE app_replicas SET held=1 WHERE replica_id=$1`, replicaA)

	// The candidate's surge worker never becomes ready: promotion is refused, and once past
	// its startup bound the worker is released as dead. Its replacement waits out the
	// dead-start backoff; then, once the release is confirmed, a fresh surge worker replaces it.
	opB := x.stage("b")
	x.pass(ScaleReport{CandidateAllocated: 1})
	failed := x.only(opB.RevisionID)
	if x.promote(opB) {
		t.Fatal("promoted a failed candidate")
	}
	x.exec(`UPDATE app_allocations SET created_at=created_at-interval '2 minutes' WHERE allocation_id=$1`, failed)
	if got, err := ScaleOnce(x.ctx, x.cfg); err != nil || got != (ScaleReport{ReleasedDead: 1, StartBackoff: 1}) {
		t.Fatalf("dead candidate pass: %+v %v", got, err)
	}
	x.invariants()
	x.settle()
	x.pass(ScaleReport{StartBackoff: 1})
	x.ageDeadReleases(opB.RevisionID, deadStartBackoff(1))
	x.pass(ScaleReport{CandidateAllocated: 1})
	retry := x.only(opB.RevisionID)
	if retry == failed {
		t.Fatal("the dead candidate worker was reused")
	}
	x.serve(retry)
	if !x.promote(opB) {
		t.Fatal("the replacement candidate was not promoted")
	}
	// The pinned session keeps the old worker; it drains once empty.
	x.pass(ScaleReport{})
	x.exec(`UPDATE app_replicas SET held=0 WHERE replica_id=$1`, replicaA)
	x.pass(ScaleReport{ReleasedStale: 1})

	// Rollback stages A's exact release as a fresh candidate on its own surge worker.
	back, err := x.s.StageOrgRollback(x.ctx, x.key, x.org, fleetApp, "rollback-a", revA)
	if err != nil {
		t.Fatal(err)
	}
	if back.RevisionID == revA {
		t.Fatal("rollback reused the historical revision instead of a fresh candidate")
	}
	x.prepare(back.RevisionID)
	x.pass(ScaleReport{CandidateAllocated: 1})
	// Ready but not yet probed through the gateway path: promotion is still refused.
	rollbackWorker := x.only(back.RevisionID)
	x.ready(rollbackWorker, "replica-"+rollbackWorker)
	if x.promote(back) {
		t.Fatal("promoted a candidate before its gateway-path probe")
	}
	x.exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id=$1`, "replica-"+rollbackWorker)
	if !x.promote(back) {
		t.Fatal("the rollback candidate was not promoted")
	}
	x.pass(ScaleReport{ReleasedStale: 1})
	if open := x.open(); len(open) != 1 || len(open[back.RevisionID]) != 1 {
		t.Fatalf("after rollback: %v", open)
	}
}

func TestPgAcceptanceControllerDeathDuringAmbiguousSurgeAndLostScaleOut(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	x.serve(x.only(revA))

	// The surge create's reply is lost and the controller dies.
	opB := x.stage("b")
	x.cloud.mode = "ambiguous_created"
	if got, err := ScaleOnce(x.ctx, x.cfg); err != nil || got != (ScaleReport{ProviderFailures: ProviderCreateFailures{Ambiguous: 1}}) {
		t.Fatalf("ambiguous surge pass: %+v %v", got, err)
	}
	ambiguous := x.only(opB.RevisionID)
	old := x.alloc
	x.alloc = newAllocator(t, x.s, x.cloud)
	x.cfg.Allocator = x.alloc
	if err := old.Release(x.ctx, ambiguous); !errors.Is(err, ErrFenced) {
		t.Fatalf("the dead controller still wrote: %v", err)
	}
	// The new controller counts the unknown surge as supply, never creates a second one, and
	// adopts the resource the lost reply created.
	x.cloud.mode = "ok"
	x.pass(ScaleReport{})
	if st := state(t, x.alloc, ambiguous); st.State != AllocRunning {
		t.Fatalf("ambiguous surge was not adopted: %+v", st)
	}

	// A scale-out create is lost with nothing created. It is concluded absent only after the
	// grace period and an empty inspection, then replaced by a new allocation.
	x.waiters(2)
	x.cloud.mode = "ambiguous_absent"
	x.pass(ScaleReport{ProviderFailures: ProviderCreateFailures{Ambiguous: 1}})
	lost := ""
	for _, id := range x.open()[revA] {
		if state(t, x.alloc, id).State == AllocUnknown {
			lost = id
		}
	}
	if lost == "" {
		t.Fatalf("no unknown scale-out allocation: %v", x.open())
	}
	x.cloud.mode = "ok"
	x.pass(ScaleReport{})
	time.Sleep(400 * time.Millisecond)
	x.settle()
	if st := state(t, x.alloc, lost); st.State != AllocAbsent {
		t.Fatalf("lost create after grace: %+v", st)
	}
	x.pass(ScaleReport{Allocated: 1})
	// A fresh worker missing from a lagging listing is not concluded gone.
	ids := x.open()[revA]
	fresh := ids[len(ids)-1] // open lists allocations by creation time
	if fresh == lost || state(t, x.alloc, fresh).State != AllocRunning {
		t.Fatalf("no fresh replacement worker: %v", ids)
	}
	x.cloud.mu.Lock()
	for ref, r := range x.cloud.resources {
		if r.AllocationID == fresh {
			x.cloud.hidden[ref] = true
		}
	}
	x.cloud.mu.Unlock()
	if r := x.reconcile(); r.Exited != 0 || state(t, x.alloc, fresh).State != AllocRunning {
		t.Fatalf("listing lag ended a fresh worker: %+v", r)
	}
}

func TestPgAcceptancePendingTerminationAndPartialChildDeletion(t *testing.T) {
	x := newAcceptance(t)
	one := 1
	if err := x.s.UpdateOrgFleetLimits(x.ctx, x.org, FleetLimitsUpdate{MaxAllocations: &one}); err != nil {
		t.Fatal(err)
	}
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	first := x.only(revA)
	x.serve(first)
	// The worker is released, but the instance shuts down slowly and leaves a volume whose
	// first deletion fails. Until all of it is gone the release holds quota.
	x.cloud.leak["volume"] = "available"
	x.cloud.deleteFails = 1
	if err := x.alloc.Release(x.ctx, first); err != nil {
		t.Fatal(err)
	}
	if r := x.reconcile(); r.Confirmed != 0 {
		t.Fatalf("a shutting-down instance confirmed its release: %+v", r)
	}
	// The organization's one-allocation limit still counts the unsettled release, so the
	// warm floor waits instead of exceeding it.
	if got, err := ScaleOnce(x.ctx, x.cfg); err != nil || got != (ScaleReport{QuotaRefused: 1}) {
		t.Fatalf("scale next to a pending termination: %+v %v", got, err)
	}
	x.reconcile()
	x.cloud.settleAll()
	// The failed deletion is reported, and the release stays pending with its quota held.
	if r, err := x.alloc.Reconcile(x.ctx); err == nil || r.CleanupPending != 1 || state(t, x.alloc, first).State != AllocTerminating {
		t.Fatalf("failed child deletion: %+v %v %+v", r, err, state(t, x.alloc, first))
	}
	x.invariants()
	if r := x.reconcile(); r.CleanupPending != 1 {
		t.Fatalf("retried child deletion: %+v", r)
	}
	if r := x.reconcile(); r.Confirmed != 1 || state(t, x.alloc, first).State != AllocTerminated {
		t.Fatalf("release after the volume was gone: %+v", r)
	}
	if len(x.cloud.deletes) != 2 {
		t.Fatalf("child deletes %v, want one failure then one success", x.cloud.deletes)
	}
	// Only now is the warm floor restored.
	x.pass(ScaleReport{Allocated: 1})
}

func TestPgAcceptanceSaturationAndStuckDeviceBaseline(t *testing.T) {
	x := newAcceptance(t)
	x.cfg.MaxAllocations = 2
	revA := x.active()
	// Queued demand beyond the cluster cap saturates at the cap.
	x.waiters(3)
	x.pass(ScaleReport{Allocated: 2})
	x.pass(ScaleReport{})
	// A staged candidate cannot surge past the cap and creates nothing.
	opC := x.stage("c")
	x.pass(ScaleReport{SurgeRefused: 1})
	if _, err := x.s.CancelOrgDeployment(x.ctx, x.key, x.org, fleetApp, opC.ID); err != nil {
		t.Fatal(err)
	}
	ids := x.open()[revA]
	for _, id := range ids {
		x.serve(id)
	}
	// One worker's device never returns to its idle baseline, so its recycle fails and it
	// has no usable replica. Past its startup bound it is released as dead; capacity is
	// replaced only after that release is confirmed, never above the cap.
	stuck := ids[0]
	x.exec(`UPDATE app_replicas SET state='failed' WHERE agent_id=$1`, stuck)
	x.exec(`UPDATE app_allocations SET created_at=created_at-interval '2 minutes' WHERE allocation_id=$1`, stuck)
	if got, err := ScaleOnce(x.ctx, x.cfg); err != nil || got != (ScaleReport{ReleasedDead: 1}) {
		t.Fatalf("stuck worker pass: %+v %v", got, err)
	}
	x.invariants()
	x.settle()
	if st := state(t, x.alloc, stuck); st.State != AllocTerminated {
		t.Fatalf("stuck worker release: %+v", st)
	}
	x.pass(ScaleReport{Allocated: 1})
	if open := x.open()[revA]; len(open) != 2 {
		t.Fatalf("capacity after replacing the stuck worker: %v", open)
	}
}

func TestPgAcceptanceArchiveDrainsDedicatedWorkersBeforeDelete(t *testing.T) {
	x := newAcceptance(t)
	revA := x.active()
	x.pass(ScaleReport{Allocated: 1})
	worker := x.only(revA)
	replica := x.serve(worker)
	x.exec(`UPDATE app_replicas SET held=1 WHERE replica_id=$1`, replica)
	x.cloud.leak["volume"] = "available"
	archived := func() bool {
		t.Helper()
		if err := x.s.ReconcileOrgArchives(x.ctx); err != nil {
			t.Fatal(err)
		}
		st, err := x.s.OrgArchiveStatus(x.ctx, x.key, x.org)
		if err != nil {
			t.Fatal(err)
		}
		return st.ArchivedAt != nil
	}
	if _, err := x.s.ArchiveOrganization(x.ctx, x.key, x.org); err != nil {
		t.Fatal(err)
	}
	// The pinned session keeps its worker; nothing new warms for the suspended app.
	x.pass(ScaleReport{})
	if archived() {
		t.Fatal("archived while a session was pinned")
	}
	// Once empty the worker is released, but its leaked volume keeps the release pending and
	// the archive open until the volume is deleted and the release confirmed.
	x.exec(`UPDATE app_replicas SET held=0 WHERE replica_id=$1`, replica)
	x.pass(ScaleReport{ReleasedStale: 1})
	if st := state(t, x.alloc, worker); st.State != AllocTerminating || st.ObservedPhase != ObservedCleanupPending {
		t.Fatalf("release with a leaked volume: %+v", st)
	}
	if archived() {
		t.Fatal("archived while an owned volume remained")
	}
	x.settle()
	if st := state(t, x.alloc, worker); st.State != AllocTerminated || !archived() {
		t.Fatalf("archive after confirmed cleanup: %+v", st)
	}
	x.pass(ScaleReport{})
}
