package appdir

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type BuildVMDispatch string

const (
	BuildVMUndispatched BuildVMDispatch = ""
	BuildVMDispatched   BuildVMDispatch = "dispatched"
	BuildVMFenced       BuildVMDispatch = "fenced"
	BuildVMRejected     BuildVMDispatch = "rejected"
)

// AdmitBuildVMDispatch consumes the right to send a provider create exactly once.
// It competes under the build job lock with a stop that fences an unsent request.
func (s *Store) AdmitBuildVMDispatch(ctx context.Context, job BuildJob, attempt string) error {
	return s.buildJobTx(ctx, job.ID, func(tx pgx.Tx, op managedDeployment, current BuildJob, archived bool) error {
		launch, err := readBuildExecution(ctx, tx, current.ID, job.Fence)
		if err != nil {
			return err
		}
		if launch.AttemptID != attempt || (launch.State != "launching" && launch.State != "unknown") ||
			archived || op.State != "running" || op.RevisionID != "" || op.expired {
			return ErrStateConflict
		}
		matches, err := buildTargetMatches(ctx, tx, current.Organization, op.ID)
		if err != nil {
			return err
		}
		if !matches {
			return ErrStateConflict
		}
		if _, err := managedDeployActor(ctx, tx, current.Organization, op); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO app_build_vm_dispatch(attempt_id,state)
SELECT $1,'dispatched' FROM app_build_jobs
WHERE job_id=$2 AND fence=$3 AND state='leased' AND lease_until>clock_timestamp() AND deadline>clock_timestamp()
ON CONFLICT (attempt_id) DO NOTHING`, attempt, current.ID, job.Fence)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

func (s *Store) ReadBuildVMDispatch(ctx context.Context, attempt string) (BuildVMDispatch, error) {
	var state BuildVMDispatch
	err := s.pool.QueryRow(ctx, `
SELECT COALESCE(d.state,'') FROM app_build_launches l LEFT JOIN app_build_vm_dispatch d USING(attempt_id)
WHERE l.attempt_id=$1`, attempt).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, ErrNotFound
	}
	return state, err
}

// FenceBuildVMDispatch permanently prevents a create that has yet to be sent.
// A previously dispatched request remains dispatched even while EC2 is silent.
func (s *Store) FenceBuildVMDispatch(ctx context.Context, attempt string) (BuildVMDispatch, error) {
	var id string
	err := s.pool.QueryRow(ctx, "SELECT job_id FROM app_build_launches WHERE attempt_id=$1", attempt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return BuildVMUndispatched, ErrNotFound
	}
	if err != nil {
		return BuildVMUndispatched, err
	}
	var state BuildVMDispatch
	err = s.buildJobTx(ctx, id, func(tx pgx.Tx, _ managedDeployment, job BuildJob, _ bool) error {
		launch, err := readBuildExecution(ctx, tx, id, job.Fence)
		if err != nil {
			return err
		}
		if launch.AttemptID != attempt || launch.State != "stop_requested" {
			return ErrStateConflict
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO app_build_vm_dispatch(attempt_id,state) VALUES($1,'fenced') ON CONFLICT (attempt_id) DO NOTHING`, attempt); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT state FROM app_build_vm_dispatch WHERE attempt_id=$1", attempt).Scan(&state)
	})
	return state, err
}

// RejectBuildVMDispatch is called only when the provider definitively refused
// the sole create request. Timeouts and absent inventory do not qualify.
func (s *Store) RejectBuildVMDispatch(ctx context.Context, attempt string) error {
	tag, err := s.pool.Exec(ctx, `
UPDATE app_build_vm_dispatch SET state='rejected',updated_at=clock_timestamp()
WHERE attempt_id=$1 AND state='dispatched'`, attempt)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return err
}

func refuseUnconfirmedVMStop(ctx context.Context, tx pgx.Tx, id string, fence int64) error {
	var installed bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_vm_dispatch') IS NOT NULL").Scan(&installed); err != nil || !installed {
		return err
	}
	var unconfirmed bool
	err := tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM app_build_launches l JOIN app_build_vm_dispatch d USING(attempt_id)
WHERE l.job_id=$1 AND l.fence=$2 AND l.state<>'stopped' AND d.state='dispatched')`, id, fence).Scan(&unconfirmed)
	if err == nil && unconfirmed {
		return ErrStateConflict
	}
	return err
}
