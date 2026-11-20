package appdir

import (
	"testing"
	"time"
)

func TestColdStartStepsAreOrderedAndMediansAreNearestRank(t *testing.T) {
	steps := coldStartStepsOf(map[string][]float64{
		LaunchReplicaClaimed:   {4, 2},
		LaunchProviderRunning:  {30, 10, 20},
		LaunchArtifactVerified: {7},
		LaunchAdmittable:       {100},
	}, []float64{120, 90, 300})
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	want := []string{LaunchProviderRunning, LaunchArtifactVerified, LaunchReplicaClaimed, LaunchAdmittable}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("order %v", names)
		}
	}
	if steps[0].Count != 3 || steps[0].P50Seconds != 20 || steps[0].P95Seconds != 30 {
		t.Fatalf("running %+v", steps[0])
	}
	if p := percentileOf([]float64{120, 90, 300}, 50); p == nil || *p != 120 {
		t.Fatalf("median %v", p)
	}
	if p := percentileOf(nil, 50); p != nil {
		t.Fatalf("empty median %v", p)
	}
}

func TestPgConsoleColdStartAggregatesLaunchMilestones(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	t0 := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Microsecond)
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, org_revision_id, profile_id, placement, reservation)
VALUES ('alloc-cold-1','local',$1,'spec-a','intent','ctl',1,$2,$2,$3,'rev_cost_1','local-l4','local','')`,
		f.app, t0, f.org)
	// Replace the trigger-written intent with a controlled timeline.
	f.exec(t, `DELETE FROM app_allocation_timeline WHERE allocation_id='alloc-cold-1'`)
	for _, e := range []struct {
		name string
		at   time.Duration
	}{
		{LaunchIntent, 0},
		{LaunchProviderRunning, 30 * time.Second},
		{LaunchAgentJoined, 90 * time.Second},
		{LaunchArtifactVerified, 120 * time.Second},
	} {
		f.exec(t, `INSERT INTO app_allocation_timeline (allocation_id,name,at) VALUES ('alloc-cold-1',$1,$2)`, e.name, t0.Add(e.at))
	}
	f.exec(t, `
INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ('alloc-cold-1','agent',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`)
	f.exec(t, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, held,
  generation, restart_after_session, state, org_revision_id)
VALUES ('rep-cold-1',$1,'spec-a','alloc-cold-1',1,'http://127.0.0.1:9/echo',1,0,1,false,'ready','rev_cost_1')`, f.app)
	f.exec(t, `DELETE FROM app_replica_timeline WHERE replica_id='rep-cold-1'`)
	f.exec(t, `INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name,at)
VALUES ('rep-cold-1',1,1,'state','starting',$1)`, t0.Add(130*time.Second))
	f.exec(t, `INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name,at)
VALUES ('rep-cold-1',1,1,'gateway_path','healthy',$1)`, t0.Add(200*time.Second))

	got, err := f.ConsoleColdStart(ctx, f.owner, f.org, f.app, "24h")
	if err != nil {
		t.Fatal(err)
	}
	if got.Launches != 1 {
		t.Fatalf("launches %d", got.Launches)
	}
	steps := map[string]ColdStartStep{}
	for _, s := range got.Steps {
		steps[s.Name] = s
	}
	for name, want := range map[string]float64{
		LaunchProviderRunning: 30, LaunchAgentJoined: 60, LaunchArtifactVerified: 30,
		LaunchReplicaClaimed: 10, LaunchAdmittable: 70,
	} {
		if s, ok := steps[name]; !ok || s.Count != 1 || s.P50Seconds != want {
			t.Fatalf("step %s: %+v (present %v)", name, s, ok)
		}
	}
	if got.AdmittableP50Seconds == nil || *got.AdmittableP50Seconds != 200 {
		t.Fatalf("admittable %v", got.AdmittableP50Seconds)
	}
	if _, err := f.ConsoleColdStart(ctx, f.owner, f.org, f.app, "2h"); err == nil {
		t.Fatal("unknown window accepted")
	}
	// The worker detail carries the same launch, one click down.
	worker, err := f.ConsoleWorker(ctx, f.owner, f.org, f.app, "alloc-cold-1")
	if err != nil || worker.Launch == nil || len(worker.Launch.Milestones) != 5 {
		t.Fatalf("worker launch %+v %v", worker.Launch, err)
	}
}
