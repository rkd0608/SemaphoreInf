package appdir

import (
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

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
