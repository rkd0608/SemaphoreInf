package appdir

import (
	"errors"
	"testing"
)

func TestPgBuildVMDispatchFencesDelayedCreate(t *testing.T) {
	s, ids := newBuildJobFixture(t)
	ctx := t.Context()
	claim := func(id string) (BuildJob, BuildExecution) {
		t.Helper()
		job, err := s.ClaimBuildJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		attempt, _, start, stop, err := s.prepareBuildExecution(ctx, id, job.Fence, job.Lease)
		if err != nil || !start || stop {
			t.Fatal("launch intent not admitted", start, stop, err)
		}
		return job, attempt
	}
	expire := func(job BuildJob) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, "UPDATE app_build_jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE job_id=$1", job.ID); err != nil {
			t.Fatal(err)
		}
		_, _, start, stop, err := s.prepareBuildExecution(ctx, job.ID, job.Fence, job.Lease)
		if err != nil || start || !stop {
			t.Fatal("stop intent not admitted", start, stop, err)
		}
	}

	job, attempt := claim(ids[0])
	expire(job)
	if phase, err := s.FenceBuildVMDispatch(ctx, attempt.AttemptID); err != nil || phase != BuildVMFenced {
		t.Fatal("stop did not fence unsent dispatch", phase, err)
	}
	if err := s.AdmitBuildVMDispatch(ctx, job, attempt.AttemptID); !errors.Is(err, ErrStateConflict) {
		t.Fatal("delayed start was admitted after fence", err)
	}
	if err := s.ConfirmBuildJobStopped(ctx, job.ID, job.Fence, "executor_stopped"); err != nil {
		t.Fatal(err)
	}

	job, attempt = claim(ids[1])
	if err := s.AdmitBuildVMDispatch(ctx, job, attempt.AttemptID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdmitBuildVMDispatch(ctx, job, attempt.AttemptID); !errors.Is(err, ErrStateConflict) {
		t.Fatal("duplicate provider create was admitted", err)
	}
	expire(job)
	if phase, err := s.FenceBuildVMDispatch(ctx, attempt.AttemptID); err != nil || phase != BuildVMDispatched {
		t.Fatal("stop lost an outstanding dispatch", phase, err)
	}
	if err := s.ConfirmBuildJobStopped(ctx, job.ID, job.Fence, "executor_stopped"); !errors.Is(err, ErrStateConflict) {
		t.Fatal("manual stop bypassed confirmed provider cleanup", err)
	}
	stopped, err := s.recordBuildObservation(ctx, attempt, BuildExecutionObservation{
		AttemptID: attempt.AttemptID, State: "stopped", Handle: "fixture-confirmed",
	}, true)
	if err != nil || stopped.State != "stopped" {
		t.Fatal("confirmed observation did not release the job", stopped, err)
	}
}
