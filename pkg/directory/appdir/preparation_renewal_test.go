package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ADR-141 amendment 2: a live preparer renews its own lease; nobody revives a lapsed one, and a
// finished job is not renewed.
func TestPgRenewArtifactPreparationExtendsOnlyTheLiveOwner(t *testing.T) {
	f := newPreparedFleet(t)
	weights := f.spec
	weights.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights", Size: 2, SHA256: "sha256:" + strings.Repeat("ab", 32)},
	}}
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "renewal", f.specJSON(weights), f.digest(weights), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	job, err := f.s.EnsureArtifactPreparation(f.ctx, f.org, fleetApp, staged.RevisionID)
	if err != nil || job.Token == "" {
		t.Fatalf("job %+v %v", job, err)
	}
	// Age the lease to five minutes left; a renewal puts it back to twenty.
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_artifact_preparation SET expires_at=clock_timestamp()+interval '5 minutes' WHERE job_id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	expires, err := f.s.RenewArtifactPreparation(f.ctx, job.ID, job.Token)
	if err != nil || time.Until(expires) < 19*time.Minute {
		t.Fatalf("renewal %v %v", expires, err)
	}
	cases := []struct {
		name  string
		setup string
		token string
	}{
		{"wrong token", "", "apj_" + strings.Repeat("0", 64)},
		{"lapsed lease", `UPDATE app_org_artifact_preparation SET expires_at=clock_timestamp()-interval '1 second' WHERE job_id=$1`, job.Token},
		{"finished job", `UPDATE app_org_artifact_preparation SET expires_at=clock_timestamp()+interval '5 minutes', prepared_at=clock_timestamp() WHERE job_id=$1`, job.Token},
		{"malformed token", "", "nope"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.setup != "" {
				if _, err := f.s.pool.Exec(f.ctx, c.setup, job.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.s.RenewArtifactPreparation(f.ctx, job.ID, c.token); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("renewal = %v, want ErrUnauthorized", err)
			}
		})
	}
}

func TestPgRenewManagedBuildPreparationKeepsTheClaimWithinTheDeadline(t *testing.T) {
	s, jobs := newBuildJobFixture(t)
	ctx := t.Context()
	var w ManagedBuildPreparation
	if err := s.pool.QueryRow(ctx, "SELECT o.operation_id,o.org_id,o.app,o.revision_id,o.deadline FROM app_managed_deployments o JOIN app_build_jobs j USING(operation_id) WHERE j.job_id=$1", jobs[0]).Scan(&w.OperationID, &w.Organization, &w.App, &w.Revision, &w.Deadline); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimManagedBuildPreparation(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE app_managed_deployments SET preparation_lease_until=clock_timestamp()+interval '1 minute', deadline=clock_timestamp()+interval '2 hours' WHERE operation_id=$1", w.OperationID); err != nil {
		t.Fatal(err)
	}
	until, err := s.RenewManagedBuildPreparation(ctx, claimed)
	if err != nil || time.Until(until) < 19*time.Minute {
		t.Fatalf("renewal %v %v", until, err)
	}
	// Never past the operation's deadline.
	if _, err := s.pool.Exec(ctx, "UPDATE app_managed_deployments SET deadline=clock_timestamp()+interval '3 minutes' WHERE operation_id=$1", w.OperationID); err != nil {
		t.Fatal(err)
	}
	if until, err = s.RenewManagedBuildPreparation(ctx, claimed); err != nil || time.Until(until) > 3*time.Minute {
		t.Fatalf("renewal past the deadline %v %v", until, err)
	}
	// Another attempt's claim and a lapsed claim are refused.
	stale := claimed
	stale.Attempt++
	if _, err := s.RenewManagedBuildPreparation(ctx, stale); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("other attempt renewed: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE app_managed_deployments SET preparation_lease_until=clock_timestamp()-interval '1 second' WHERE operation_id=$1", w.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenewManagedBuildPreparation(ctx, claimed); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("lapsed claim renewed: %v", err)
	}
}
