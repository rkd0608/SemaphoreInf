package appdir

import (
	"errors"
	"testing"
	"time"
)

func TestPgHealthSummaryCountsUnreadyGPUMachinesAndStartFailures(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	f.exec(t, `
INSERT INTO app_org_revisions (revision_id, org_id, app, spec, spec_sha256, secret_versions)
VALUES ('rev_gpu_1',$1,$2,'{"gpu":{"type":"h100","count":1}}'::jsonb,'spec-g','{}')`, f.org, f.app)
	old, young := time.Now().Add(-30*time.Minute), time.Now().Add(-2*time.Minute)
	for _, a := range []struct {
		id, state, revision string
		created             time.Time
	}{
		{"alloc-gpu-unready", "running", "rev_gpu_1", old},                        // counted, unready
		{"alloc-gpu-serving", "running", "rev_gpu_1", old},                        // counted, has a ready replica
		{"alloc-gpu-booting", "intent", "rev_gpu_1", young},                       // counted, too young to be unready
		{"alloc-gpu-gone", "terminated", "rev_gpu_1", old},                        // not live
		{"alloc-cpu-unready", "running", "rev_cost_1", old},                       // not a GPU machine
		{"alloc-gpu-unknown", "unknown", "rev_gpu_1", old.Add(-15 * time.Minute)}, // counted, unready, oldest
	} {
		f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, org_revision_id, profile_id, placement, reservation)
VALUES ($1,'fleet',$2,'spec-g',$3,'ctl',1,$4,$4,$5,$6,'nebius-h100','nebius','')`, a.id, f.app, a.state, a.created, f.org, a.revision)
		f.exec(t, `
INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ($1,'agent',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`, a.id)
	}
	f.exec(t, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, held,
  generation, restart_after_session, state, org_revision_id)
VALUES ('rep-serving',$1,'spec-g','alloc-gpu-serving',1,'http://127.0.0.1:9/echo',1,0,1,false,'ready','rev_gpu_1'),
       ('rep-failed',$1,'spec-g','alloc-gpu-unready',1,'http://127.0.0.1:9/echo',1,0,1,false,'failed','rev_gpu_1')`, f.app)
	f.exec(t, `UPDATE app_replicas SET org_start_failed_at=clock_timestamp(), org_start_reason='health_timeout' WHERE replica_id='rep-failed'`)
	// Both replicas were inserted moments ago, so the timeline holds two recent starts; one more
	// start from two hours ago is outside the window.
	f.exec(t, `INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name,at)
VALUES ('rep-serving',1,1,'state','starting',clock_timestamp()),
       ('rep-failed',1,1,'state','starting',clock_timestamp()),
       ('rep-failed',1,1,'state','starting',clock_timestamp()-interval '2 hours')`)

	got, err := f.HealthSummary(ctx, 10*time.Minute, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.GPUAllocations != 4 || got.GPUAllocationsUnready != 2 || got.OldestUnreadyMinutes < 44 || got.OldestUnreadyMinutes > 46 {
		t.Fatalf("gpu machines = %+v, want 4 live, 2 unready, oldest 45 minutes", got)
	}
	if got.ReplicaStartFailures != 1 {
		t.Fatalf("start failures = %d, want 1", got.ReplicaStartFailures)
	}
	// The insert trigger records each replica's first state too, so count the recent starts the
	// fixture can see rather than a fixed number.
	if got.ReplicaStarts < 2 {
		t.Fatalf("replica starts = %d, want the two recent ones", got.ReplicaStarts)
	}
	if _, err := f.HealthSummary(ctx, 0, time.Minute); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a zero unready age: %v", err)
	}
}
