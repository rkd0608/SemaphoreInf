package appdir

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

func newBuildJobFixture(t *testing.T) (*Store, []string) {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	for _, file := range []string{"0082_managed_deployments.sql", "0099_managed_preparation_outcomes.sql", "0083_build_source_intents.sql", "0084_build_source_uploads.sql", "0085_build_executor_leases.sql", "0086_build_launch_intents.sql", "0088_build_vm_dispatch.sql"} {
		if err := s.Migrate(ctx, "../../../infra/migrations/"+file); err != nil {
			t.Fatal(err)
		}
	}
	token, _, err := s.IssueLocalIdentity(ctx, "job-owner", "job-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, token, "build job")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec("echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	var jobs []string
	for _, name := range []string{"joba", "jobb"} {
		spec.Name = name
		body, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		manifest := buildsource.Manifest{PolicyVersion: buildsource.PolicyVersion, Dockerfile: "Dockerfile",
			Files: []buildsource.File{{Path: "Dockerfile", Size: 1, SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("x")))}}}
		op, err := s.RegisterBuildSource(ctx, token, org.ID, name, name, BuildSourceRequest{Source: manifest, Spec: body})
		if err != nil {
			t.Fatal(err)
		}
		// Seed the trusted verified-receipt boundary. The appapi integration test
		// separately drives real extraction and automatic job creation.
		upload, job := newOrgID("bsu_"), "bld_"+op.ID[4:]
		if _, err := s.pool.Exec(ctx, `INSERT INTO app_build_source_uploads
(upload_id,org_id,operation_id,archive_sha256,archive_bytes,token_hash,expires_at,state)
VALUES($1,$2,$3,'fixture',1,'fixture',clock_timestamp(),'verified')`, upload, org.ID, op.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "UPDATE app_build_sources SET verified_upload_id=$2 WHERE operation_id=$1", op.ID, upload); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO app_build_jobs(job_id,operation_id,org_id,upload_id,deadline)
VALUES($1,$2,$3,$4,clock_timestamp()+interval '30 minutes')`, job, op.ID, org.ID, upload); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	return s, jobs
}

func TestPgBuildJobLeaseLossKeepsExecutorSlot(t *testing.T) {
	s, jobs := newBuildJobFixture(t)
	ctx := t.Context()
	first, err := s.ClaimBuildJob(ctx, jobs[0])
	if err != nil || first.Fence != 1 || first.Lease == "" {
		t.Fatalf("claim: %+v %v", first, err)
	}
	if _, err := s.ClaimBuildJob(ctx, jobs[1]); !errors.Is(err, ErrStateConflict) {
		t.Fatal("second concurrent executor admitted", err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE app_build_jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE job_id=$1", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RenewBuildJob(ctx, first.ID, first.Fence, first.Lease); !errors.Is(err, ErrStateConflict) {
		t.Fatal("expired executor renewed", err)
	}
	if err := s.ReconcileBuildJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimBuildJob(ctx, jobs[0]); !errors.Is(err, ErrStateConflict) {
		t.Fatal("lost attempt was relaunched", err)
	}
	if _, err := s.ClaimBuildJob(ctx, jobs[1]); !errors.Is(err, ErrStateConflict) {
		t.Fatal("lost attempt freed its executor slot", err)
	}
	cleaned := 0
	if _, err := s.pool.Exec(ctx, "UPDATE app_build_source_uploads SET expires_at=clock_timestamp()-interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE app_managed_deployments SET updated_at=clock_timestamp()-interval '25 hours' WHERE state='failed'"); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanupBuildSourceUploads(ctx, func(string) error { cleaned++; return nil }); err != nil || cleaned != 0 {
		t.Fatal("lost executor's source pin was removed", err)
	}
	if err := s.ConfirmBuildJobStopped(ctx, first.ID, first.Fence+1, "executor_stopped"); !errors.Is(err, ErrStateConflict) {
		t.Fatal("wrong fence released a live attempt", err)
	}
	if err := s.ConfirmBuildJobStopped(ctx, first.ID, first.Fence, "executor_stopped"); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimBuildJob(ctx, jobs[1])
	if err != nil {
		t.Fatal("confirmed termination did not free org slot", err)
	}
	if err := s.ConfirmBuildJobStopped(ctx, second.ID, second.Fence, "executor_stopped"); err != nil {
		t.Fatal(err)
	}
}
