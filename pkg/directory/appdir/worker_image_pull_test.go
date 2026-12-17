package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// ADR-150: the worker learns its image with the weights, so it can pull both at once, and its
// pull milestones show in the allocation's start timeline.
func TestPgWorkerPullsItsMirrorBesideTheWeights(t *testing.T) {
	f := newPreparedFleet(t)
	const migrations = "../../../infra/migrations/"
	if err := f.s.Migrate(f.ctx, migrations+"0067_placement_artifacts.sql", migrations+"0068_allocation_catalog_placement.sql",
		migrations+"0070_placement_image_ref.sql", migrations+"0071_placement_copy_cleanup.sql"); err != nil {
		t.Fatal(err)
	}
	revision := f.activeRevision()
	allocation, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, revision, 1)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.NewWorkerChallenge(f.ctx, allocation.ID, "fixture-public-key")
	if err != nil {
		t.Fatal(err)
	}
	route := WorkerRoute{Host: "10.0.0.9", IngressPort: 18443}
	credential, err := f.s.RedeemWorkerChallenge(f.ctx, q, route)
	if err != nil {
		t.Fatal(err)
	}
	dir := PreparedWorkerDirectory{Store: f.s, WorkerToken: credential.Token}
	member, err := dir.Join(f.ctx, KindAgent, allocation.ID, route.Host, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// Without a placement copy the delivery carries the verified image itself.
	input, err := f.s.WorkerArtifactAccess(f.ctx, allocation.ID, credential.Token)
	if err != nil || input.Image == nil || input.Image.PullReference != "" || input.Image.Reference != f.runImage(revision) {
		t.Fatalf("delivered image %+v %v", input.Image, err)
	}
	// With a copy on the worker's placement it carries the mirror the claim will carry.
	digest := input.Image.Reference[strings.LastIndex(input.Image.Reference, "@")+1:]
	mirror := "cr.nebius.example.test/placement/echo@" + digest
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_allocations SET catalog_placement='nebius-h100' WHERE allocation_id=$1`, allocation.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `INSERT INTO app_placement_artifacts (revision_id,placement,provider,artifact_sha256,image_digest,object_ref,image_ref)
VALUES ($1,'nebius-h100','nebius','sha256:x',$2,'objects/echo',$3)`, revision, digest, mirror); err != nil {
		t.Fatal(err)
	}
	input, err = f.s.WorkerArtifactAccess(f.ctx, allocation.ID, credential.Token)
	if err != nil || input.Image == nil || input.Image.PullReference != mirror || input.Image.ValidateFor(f.spec.Image) != nil {
		t.Fatalf("delivered mirror %+v %v", input.Image, err)
	}
	// A mirror of another digest is never delivered; the claim refuses it as before.
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_placement_artifacts SET image_digest='sha256:other', image_ref='cr.nebius.example.test/placement/echo@sha256:other' WHERE revision_id=$1`, revision); err != nil {
		t.Fatal(err)
	}
	if input, err = f.s.WorkerArtifactAccess(f.ctx, allocation.ID, credential.Token); err != nil || input.Image != nil {
		t.Fatalf("foreign mirror delivered %+v %v", input.Image, err)
	}

	// Pull milestones: only the worker's own credential, only known states, each kept once.
	if err := f.s.RecordWorkerImagePull(f.ctx, allocation.ID, credential.Token, "downloading"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown state: %v", err)
	}
	if err := f.s.RecordWorkerImagePull(f.ctx, allocation.ID, "wrong-token", "started"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("another credential reported: %v", err)
	}
	for _, state := range []string{"started", "started", "pulled"} {
		if err := f.s.RecordWorkerImagePull(f.ctx, allocation.ID, credential.Token, state); err != nil {
			t.Fatal(err)
		}
	}
	var started, pulled int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE name=$2), count(*) FILTER (WHERE name=$3)
FROM app_allocation_timeline WHERE allocation_id=$1`, allocation.ID, LaunchImagePullStarted, LaunchImagePulled).Scan(&started, &pulled); err != nil {
		t.Fatal(err)
	}
	if started != 1 || pulled != 1 {
		t.Fatalf("milestones started=%d pulled=%d", started, pulled)
	}
	status, err := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, fleetApp)
	if err != nil || status.Runtime == nil {
		t.Fatalf("runtime status: %+v %v", status.Runtime, err)
	}
	var timeline *StartTimeline
	for _, a := range status.Runtime.Allocations {
		if a.AllocationID == allocation.ID {
			timeline = a.Start
		}
	}
	if timeline == nil {
		t.Fatal("status has no start timeline")
	}
	names := map[string]TimelinePhase{}
	for _, p := range timeline.Phases {
		names[p.Name] = p
	}
	boot, pull := names[PhaseMachineBoot], names[PhaseImagePull]
	if boot.Seconds == nil || pull.Seconds == nil || pull.Failed || pull.StartSeconds < boot.StartSeconds {
		t.Fatalf("timeline phases %+v", timeline.Phases)
	}
	// The first replica's start joins the timeline: claim a slot once the weights verify, and
	// read the timeline directly so a query error cannot hide behind the status read.
	if _, err := f.s.pool.Exec(f.ctx, `DELETE FROM app_placement_artifacts WHERE revision_id=$1`, revision); err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkWorkerArtifactGrantsIssued(f.ctx, allocation.ID, credential.Token); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordWorkerArtifactVerification(f.ctx, allocation.ID, credential.Token, ArtifactPreparationResult{
		SpecSHA256: input.SpecSHA256, ArtifactSHA256: input.ArtifactSHA256,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, claimed, err := dir.ClaimSlot(f.ctx, member, SlotClaim{
		ReplicaID: "pull-a", Host: route.Host, Port: route.IngressPort,
	}); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	tx, err := f.s.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(f.ctx) }()
	direct, err := readStartTimeline(f.ctx, tx, allocation.ID, revision, 0)
	if err != nil || direct == nil {
		t.Fatalf("direct timeline read: %+v %v", direct, err)
	}
	var replicaStarts int
	if err := tx.QueryRow(f.ctx, `SELECT count(*) FROM app_replica_timeline WHERE replica_id='pull-a' AND kind='state' AND name='starting'`).Scan(&replicaStarts); err != nil || replicaStarts != 1 {
		t.Fatalf("replica start recorded %d %v", replicaStarts, err)
	}
	// A stopped allocation's credential no longer reports.
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_allocations SET state='terminating' WHERE allocation_id=$1`, allocation.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordWorkerImagePull(f.ctx, allocation.ID, credential.Token, "failed"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("stopped worker reported: %v", err)
	}
}
