package appdir

import (
	"context"
	"errors"
	"testing"
)

type unstartedBuildExecutor struct {
	starts, inspections, stops int
	confirmed                  bool
}

func (e *unstartedBuildExecutor) Start(context.Context, BuildJob, string) (BuildExecutionObservation, error) {
	e.starts++
	return BuildExecutionObservation{}, errors.New("Start must not be retried")
}

func (e *unstartedBuildExecutor) Inspect(_ context.Context, attempt string) (BuildExecutionObservation, error) {
	e.inspections++
	return BuildExecutionObservation{AttemptID: attempt, State: "unknown"}, nil
}

func (e *unstartedBuildExecutor) Stop(_ context.Context, attempt string) (BuildExecutionObservation, error) {
	e.stops++
	state := "unknown"
	if e.confirmed {
		state = "stopped"
	}
	return BuildExecutionObservation{AttemptID: attempt, State: state}, nil
}

func TestPgBuildLaunchAdmissionSurvivesLostResponse(t *testing.T) {
	s, jobs := newBuildJobFixture(t)
	ctx := t.Context()
	job, err := s.ClaimBuildJob(ctx, jobs[0])
	if err != nil {
		t.Fatal(err)
	}
	intent, _, admitted, stop, err := s.prepareBuildExecution(ctx, job.ID, job.Fence, job.Lease)
	if err != nil || !admitted || stop || intent.AttemptID == "" {
		t.Fatalf("launch admission: %+v %t %t %v", intent, admitted, stop, err)
	}
	// The original writer stops after committing intent, before observing whether
	// Start was sent. The successor must inspect the same identity.
	executor := &unstartedBuildExecutor{}
	verify := func(BuildJob) error {
		t.Fatal("replacement writer attempted preparation for another Start")
		return nil
	}
	readback, err := s.ReconcileBuildExecution(ctx, job.ID, job.Fence, job.Lease, executor, verify)
	if !errors.Is(err, ErrBuildExecutionUnknown) || readback.AttemptID != intent.AttemptID ||
		executor.starts != 0 || executor.inspections != 1 {
		t.Fatalf("ambiguous launch retried: %+v %v", readback, err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE app_build_jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE job_id=$1", job.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileBuildJobs(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = s.ReconcileBuildExecution(ctx, job.ID, job.Fence, job.Lease, executor, verify)
	if !errors.Is(err, ErrBuildExecutionUnknown) || executor.stops != 1 || executor.starts != 0 {
		t.Fatal("unknown stop released or relaunched the attempt", err)
	}
	if _, err := s.ClaimBuildJob(ctx, jobs[1]); !errors.Is(err, ErrStateConflict) {
		t.Fatal("ambiguous launch released capacity", err)
	}
	executor.confirmed = true
	terminal, err := s.ReconcileBuildExecution(ctx, job.ID, job.Fence, job.Lease, executor, verify)
	if err != nil || terminal.State != "stopped" || executor.stops != 2 || executor.starts != 0 {
		t.Fatalf("stop reconciliation: %+v %v", terminal, err)
	}
	next, err := s.ClaimBuildJob(ctx, jobs[1])
	if err != nil {
		t.Fatal("confirmed stop did not release org capacity", err)
	}
	if err := s.ConfirmBuildJobStopped(ctx, next.ID, next.Fence, "executor_stopped"); err != nil {
		t.Fatal(err)
	}
}
