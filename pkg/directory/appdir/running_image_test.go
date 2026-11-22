package appdir

import (
	"errors"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/ingress"
)

// startingReplica records a joined, verified worker with one starting replica.
func (f *preparedFleet) startingReplica(allocation, replica string) Member {
	f.t.Helper()
	var ref, revision, specSHA, app string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT provider_ref,org_revision_id,spec_sha256,app FROM app_allocations WHERE allocation_id=$1`,
		allocation).Scan(&ref, &revision, &specSHA, &app); err != nil {
		f.t.Fatal(err)
	}
	m, err := f.s.Join(f.ctx, KindAgent, allocation, "127.0.0.1", 3600e9)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`
INSERT INTO app_worker_enrollment (allocation_id,provider_ref,challenge,challenge_expires_at,public_key,agent_epoch,artifact_verified_epoch,artifact_verified_at)
VALUES ($1,$2,'wn_'||$1,now(),'key-'||$1,$3,$3,now())`, allocation, ref, m.Epoch)
	f.exec(`
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id,ingress_identity)
VALUES ($1,$2,$3,$4,$5,'https://127.0.0.1:18443',1,true,'starting',$6,$7)`,
		replica, app, specSHA, allocation, m.Epoch, revision, ingress.WorkerIdentity(allocation, m.Epoch))
	return m
}

func TestPgReadinessRequiresTheRevisionsRunningImage(t *testing.T) {
	f := newPreparedFleet(t)
	if err := f.s.Migrate(f.ctx, "../../../infra/migrations/0069_replica_running_image.sql"); err != nil {
		t.Fatal(err)
	}
	f.cfg.MaxAllocations = 1
	f.scale(ScaleReport{Allocated: 1})
	revision := f.active()
	allocation := f.open()[revision][0]
	worker := f.startingReplica(allocation, "image-replica")
	var reference, config string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT resolved_image->>'reference', resolved_image->>'config_digest' FROM app_org_revisions WHERE revision_id=$1`,
		revision).Scan(&reference, &config); err != nil || config == "" {
		t.Fatalf("fixture revision has no verified image: %v", err)
	}
	_, manifest, _ := strings.Cut(reference, "@")
	d := f.s.PreparedWorkers()

	// No report: the worker cannot become ready.
	if err := d.Transition(f.ctx, worker, "image-replica", StateStarting, StateReady); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("ready without a running image: %v", err)
	}
	// A different image is refused when reported, and could not pass the trigger either.
	other := "sha256:" + strings.Repeat("e", 64)
	if err := d.RecordRunningImage(f.ctx, worker, "image-replica", other); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("a foreign image was recorded: %v", err)
	}
	f.exec(`UPDATE app_replicas SET running_image=$1 WHERE replica_id='image-replica'`, other)
	if err := d.Transition(f.ctx, worker, "image-replica", StateStarting, StateReady); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("ready with a foreign image: %v", err)
	}
	// Another epoch cannot report for this replica.
	stale := worker
	stale.Epoch++
	if err := d.RecordRunningImage(f.ctx, stale, "image-replica", config); err == nil {
		t.Fatal("another epoch reported the running image")
	}
	// Docker may name the image by its config or its manifest digest; both are the revision's.
	if err := d.RecordRunningImage(f.ctx, worker, "image-replica", manifest); err != nil {
		t.Fatal(err)
	}
	if err := d.Transition(f.ctx, worker, "image-replica", StateStarting, StateReady); err != nil {
		t.Fatalf("ready with the verified manifest digest: %v", err)
	}

	// A recycle replaces the container: its report is cleared and must be made again.
	if err := d.Transition(f.ctx, worker, "image-replica", StateReady, StateDraining); err != nil {
		t.Fatal(err)
	}
	if err := d.Transition(f.ctx, worker, "image-replica", StateDraining, StateRecycling); err != nil {
		t.Fatal(err)
	}
	if err := d.Transition(f.ctx, worker, "image-replica", StateRecycling, StateReady); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("recycled container became ready on the old report: %v", err)
	}
	if err := d.RecordRunningImage(f.ctx, worker, "image-replica", config); err != nil {
		t.Fatal(err)
	}
	if err := d.Transition(f.ctx, worker, "image-replica", StateRecycling, StateReady); err != nil {
		t.Fatalf("ready after a fresh report: %v", err)
	}
	// A ready replica takes no new report.
	if err := d.RecordRunningImage(f.ctx, worker, "image-replica", config); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("report on a ready replica: %v", err)
	}
	// R6 MC-05: the operator's allocation ledger shows the image the worker runs.
	var cluster string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT cluster FROM app_allocations WHERE allocation_id=$1`, allocation).Scan(&cluster); err != nil {
		t.Fatal(err)
	}
	rows, err := f.s.AllocationTimeline(f.ctx, cluster)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.ID == allocation {
			found = true
			if row.RunningImage != config {
				t.Fatalf("ledger running image %q, want %q", row.RunningImage, config)
			}
		}
	}
	if !found {
		t.Fatalf("allocation %s missing from its cluster's ledger", allocation)
	}
}
