package appdir

import (
	"errors"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestPgPreparationAttemptFencesAndBoundedRetries(t *testing.T) {
	s, jobs := newBuildJobFixture(t)
	ctx := t.Context()
	var w ManagedBuildPreparation
	if err := s.pool.QueryRow(ctx, "SELECT o.operation_id,o.org_id,o.app,o.revision_id,o.deadline FROM app_managed_deployments o JOIN app_build_jobs j USING(operation_id) WHERE j.job_id=$1", jobs[0]).Scan(&w.OperationID, &w.Organization, &w.App, &w.Revision, &w.Deadline); err != nil {
		t.Fatal(err)
	}
	first, err := s.ClaimManagedBuildPreparation(ctx, w)
	if err != nil || first.Attempt != 1 {
		t.Fatal(first, err)
	}
	if active, err := s.ManagedBuildPreparationActive(ctx, w.OperationID); err != nil || !active {
		t.Fatal("claimed work not active", active, err)
	}
	if _, err := s.ClaimManagedBuildPreparation(ctx, w); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("parallel lease", err)
	}
	if err := s.FinishManagedBuildPreparation(ctx, first, "preparation_completion", true); err != nil {
		t.Fatal(err)
	}
	if active, err := s.ManagedBuildPreparationActive(ctx, w.OperationID); err != nil || active {
		t.Fatal("finished work still active", active, err)
	}
	if _, err := s.ClaimManagedBuildPreparation(ctx, w); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("backoff ignored", err)
	}
	for attempt := 2; attempt <= 3; attempt++ {
		if _, err := s.pool.Exec(ctx, "UPDATE app_managed_deployments SET preparation_retry_at=clock_timestamp()-interval '1 second' WHERE operation_id=$1", w.OperationID); err != nil {
			t.Fatal(err)
		}
		next, err := s.ClaimManagedBuildPreparation(ctx, w)
		if err != nil || next.Attempt != attempt {
			t.Fatal(next, err)
		}
		if err := s.FinishManagedBuildPreparation(ctx, first, "preparation_input", false); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishManagedBuildPreparation(ctx, next, "preparation_completion", true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ClaimManagedBuildPreparation(ctx, w); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("fourth retry admitted", err)
	}
	var reason string
	var attempts int
	var retry *time.Time
	if err := s.pool.QueryRow(ctx, "SELECT preparation_reason,preparation_attempts,preparation_retry_at FROM app_managed_deployments WHERE operation_id=$1", w.OperationID).Scan(&reason, &attempts, &retry); err != nil || attempts != 3 || reason != "preparation_completion" || retry == nil {
		t.Fatal(reason, attempts, retry, err)
	}
}
