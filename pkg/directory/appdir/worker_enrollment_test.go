package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestPgArtifactFreeWorkerVerifiesCurrentEpoch(t *testing.T) {
	f := newPreparedFleet(t)
	spec := f.spec
	spec.Name, spec.Artifacts = "bare", nil
	view, err := f.s.DeployOrgAppWithImageProof(f.ctx, f.key, f.org, spec.Name, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.EnrollArtifactPreparation(f.ctx, f.org, spec.Name, view.ActiveRevision); !errors.Is(err, ErrArtifactUnprepared) {
		t.Fatalf("unneeded preparation: %v", err)
	}
	allocation, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, spec.Name, view.ActiveRevision, 1)
	if err != nil {
		t.Fatal(err)
	}
	var absent bool
	if err := f.s.pool.QueryRow(f.ctx, `SELECT artifact_sha256 IS NULL FROM app_allocations WHERE allocation_id=$1`, allocation.ID).Scan(&absent); err != nil || !absent {
		t.Fatalf("artifact absence was not persisted: %v %v", absent, err)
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
	claim := func() error {
		_, _, claimed, err := dir.ClaimSlot(f.ctx, member, SlotClaim{ReplicaID: "bare-replica", Host: route.Host, Port: route.IngressPort})
		if err == nil && !claimed {
			return ErrNoCapacity
		}
		return err
	}
	if err := claim(); err == nil {
		t.Fatal("unverified worker admitted")
	}
	input, err := f.s.WorkerArtifactAccess(f.ctx, allocation.ID, credential.Token)
	if err != nil || input.ArtifactSHA256 != "" {
		t.Fatalf("artifact-free input: %+v %v", input, err)
	}
	if err := f.s.RecordWorkerWeightProgress(f.ctx, allocation.ID, credential.Token, 1, 10); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("progress before grants: %v", err)
	}
	if err := f.s.MarkWorkerArtifactGrantsIssued(f.ctx, allocation.ID, credential.Token); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]int64{{11, 10}, {-1, 10}, {0, 0}} {
		if err := f.s.RecordWorkerWeightProgress(f.ctx, allocation.ID, credential.Token, bad[0], bad[1]); !errors.Is(err, ErrInvalid) {
			t.Fatalf("progress %v: %v", bad, err)
		}
	}
	if err := f.s.RecordWorkerWeightProgress(f.ctx, allocation.ID, "wrong-token", 1, 10); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("another credential reported progress: %v", err)
	}
	for _, n := range []int64{4, 2} { // a late, smaller report never moves progress back
		if err := f.s.RecordWorkerWeightProgress(f.ctx, allocation.ID, credential.Token, n, 10); err != nil {
			t.Fatal(err)
		}
	}
	status, err := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, spec.Name)
	if err != nil || status.Runtime == nil || len(status.Runtime.Allocations) != 1 {
		t.Fatalf("runtime status: %+v %v", status.Runtime, err)
	}
	if w := status.Runtime.Allocations[0].Weights; w == nil || w.DownloadedBytes != 4 || w.TotalBytes != 10 {
		t.Fatalf("weight progress in status: %+v", w)
	}
	result := ArtifactPreparationResult{SpecSHA256: input.SpecSHA256}
	wrong := result
	wrong.ArtifactSHA256 = "unexpected"
	if err := f.s.RecordWorkerArtifactVerification(f.ctx, allocation.ID, credential.Token, wrong); err == nil {
		t.Fatal("invented manifest admitted")
	}
	if err := f.s.RecordWorkerArtifactVerification(f.ctx, allocation.ID, credential.Token, result); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordWorkerWeightProgress(f.ctx, allocation.ID, credential.Token, 5, 10); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("progress after verification: %v", err)
	}
	if err := claim(); err != nil {
		t.Fatal(err)
	}
	member, err = dir.Join(f.ctx, KindAgent, allocation.ID, route.Host, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := claim(); err == nil {
		t.Fatal("new epoch reused old verification")
	}
}

// R7: a prepared worker's slot serves exactly its attested accelerator. A GPU revision is
// admitted only on the matching GPU slot claim; count, type and CPU-slot mismatches are
// refused, and a CPU slot still serves only CPU revisions.
func TestPgPreparedWorkerSlotServesItsOwnAccelerator(t *testing.T) {
	f := newPreparedFleet(t)
	spec := f.spec
	spec.GPU = appspec.GPU{Type: "L40S", Count: 1}
	spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = 1, 1
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "l40s-only", f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(staged.RevisionID)
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET active_revision_id=$1, desired_revision_id=$1 WHERE org_id=$2 AND app=$3`,
		staged.RevisionID, f.org, fleetApp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_registry SET spec=$2::jsonb WHERE app=$1`, fleetApp, string(f.specJSON(spec))); err != nil {
		t.Fatal(err)
	}
	worker, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, staged.RevisionID, 1)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.NewWorkerChallenge(f.ctx, worker.ID, "fixture-public-key")
	if err != nil {
		t.Fatal(err)
	}
	route := WorkerRoute{Host: "10.0.0.9", IngressPort: 18443}
	credential, err := f.s.RedeemWorkerChallenge(f.ctx, q, route)
	if err != nil {
		t.Fatal(err)
	}
	dir := PreparedWorkerDirectory{Store: f.s, WorkerToken: credential.Token}
	member, err := dir.Join(f.ctx, KindAgent, worker.ID, route.Host, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := f.s.WorkerArtifactAccess(f.ctx, worker.ID, credential.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkWorkerArtifactGrantsIssued(f.ctx, worker.ID, credential.Token); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordWorkerArtifactVerification(f.ctx, worker.ID, credential.Token, ArtifactPreparationResult{
		SpecSHA256: artifact.SpecSHA256, ArtifactSHA256: artifact.ArtifactSHA256,
	}); err != nil {
		t.Fatal(err)
	}
	claim := func(slot Slot, replica string) error {
		_, _, _, err := dir.ClaimSlot(f.ctx, member, SlotClaim{Slot: slot, ReplicaID: replica, Host: route.Host, Port: route.IngressPort})
		return err
	}
	for name, slot := range map[string]Slot{
		"count mismatch": {GPUType: "L40S", GPUCount: 2},
		"type mismatch":  {GPUType: "H100", GPUCount: 1},
		"cpu slot":       {},
	} {
		if err := claim(slot, "l40s-mismatch"); err == nil || !strings.Contains(err.Error(), "accelerator") {
			t.Fatalf("%s admitted a mismatched accelerator: %v", name, err)
		}
	}
	_, replica, claimed, err := dir.ClaimSlot(f.ctx, member, SlotClaim{
		Slot: Slot{GPUType: "L40S", GPUCount: 1}, ReplicaID: "l40s-a", Host: route.Host, Port: route.IngressPort,
	})
	if err != nil || !claimed || replica.ID != "l40s-a" {
		t.Fatalf("matching GPU slot claim: %+v %v", replica, err)
	}
}
