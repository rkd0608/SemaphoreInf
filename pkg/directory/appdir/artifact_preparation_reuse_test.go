package appdir

import (
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A revision that changes only env or command reuses the preparation of an earlier revision of
// the same app with the same artifact manifest: it is prepared at once, with no job token,
// grant or download. Changed weights, or another app, still get a real job.
func TestPgRevisionWithSameWeightsReusesPreparation(t *testing.T) {
	f := newPreparedFleet(t)
	changed := f.spec
	changed.Env = append(append([]string(nil), f.spec.Env...), "VLLM_ENABLE_CUDA_COMPATIBILITY=1")
	stage := func(key string, spec appspec.Spec) string {
		t.Helper()
		staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, key, f.specJSON(spec), f.digest(spec), nil, f.proof)
		if err != nil {
			t.Fatal(err)
		}
		return staged.RevisionID
	}
	revision := stage("env-only", changed)
	pending, err := f.s.PendingArtifactPreparations(f.ctx)
	if err != nil || len(pending) != 1 || pending[0].Revision != revision {
		t.Fatalf("new revision not pending: %+v %v", pending, err)
	}
	job, err := f.s.EnsureArtifactPreparation(f.ctx, f.org, fleetApp, revision)
	if err != nil || job.PreparedAt == nil || job.Token != "" || job.SpecSHA256 != f.digest(changed) {
		t.Fatalf("revision with the same weights was not prepared by reuse: %+v %v", job, err)
	}
	if again, err := f.s.EnsureArtifactPreparation(f.ctx, f.org, fleetApp, revision); err != nil || again.ID != job.ID {
		t.Fatalf("reused receipt not stable: %+v %v", again, err)
	}
	if pending, err := f.s.PendingArtifactPreparations(f.ctx); err != nil || len(pending) != 0 {
		t.Fatalf("still pending after reuse: %+v %v", pending, err)
	}
	status, err := f.s.OrgAppRuntimeStatus(f.ctx, f.key, f.org, fleetApp)
	if err != nil || status.Runtime == nil {
		t.Fatal(err)
	}
	for _, r := range status.Runtime.Revisions {
		if r.RevisionID == revision && r.Preparation != "prepared" {
			t.Fatalf("status %+v", r)
		}
	}

	replaced := changed
	replaced.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights", Size: 2, SHA256: "sha256:" + strings.Repeat("ef", 32)},
	}}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET desired_revision_id=active_revision_id WHERE org_id=$1 AND app=$2`, f.org, fleetApp); err != nil {
		t.Fatal(err)
	}
	revision = stage("new-weights", replaced)
	job, err = f.s.EnsureArtifactPreparation(f.ctx, f.org, fleetApp, revision)
	if err != nil || job.PreparedAt != nil || job.Token == "" {
		t.Fatalf("changed weights reused a receipt: %+v %v", job, err)
	}
}
