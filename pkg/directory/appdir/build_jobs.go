package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

type BuildJob struct {
	ID           string               `json:"id"`
	OperationID  string               `json:"operation_id"`
	Organization string               `json:"organization"`
	UploadID     string               `json:"upload_id"`
	State        string               `json:"state"`
	Fence        int64                `json:"fence"`
	Lease        string               `json:"lease,omitempty"`
	LeaseUntil   *time.Time           `json:"lease_until,omitempty"`
	Deadline     time.Time            `json:"deadline"`
	SourceSHA256 string               `json:"source_sha256"`
	Manifest     buildsource.Manifest `json:"manifest"`
}

const buildJobColumns = `j.job_id,j.operation_id,j.org_id,j.upload_id,j.state,j.fence,j.lease_until,j.deadline,s.source_sha256,s.manifest`

func readBuildJob(ctx context.Context, tx pgx.Tx, id string) (BuildJob, error) {
	var job BuildJob
	err := tx.QueryRow(ctx, `SELECT `+buildJobColumns+`
FROM app_build_jobs j JOIN app_build_sources s USING(operation_id) WHERE j.job_id=$1 FOR UPDATE OF j`, id).
		Scan(&job.ID, &job.OperationID, &job.Organization, &job.UploadID, &job.State, &job.Fence, &job.LeaseUntil,
			&job.Deadline, &job.SourceSHA256, &job.Manifest)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, ErrNotFound
	}
	return job, err
}

// buildJobTx locks the organization and target before the job, matching cancellation
// and lease admission. Callers authorize supervisor and guest actions at their own boundaries.
func (s *Store) buildJobTx(ctx context.Context, id string, run func(pgx.Tx, managedDeployment, BuildJob, bool) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var org, app, operation string
	err = tx.QueryRow(ctx, `SELECT j.org_id,o.app,j.operation_id FROM app_build_jobs j
JOIN app_managed_deployments o ON o.operation_id=j.operation_id WHERE j.job_id=$1`, id).Scan(&org, &app, &operation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var archived bool
	if err := tx.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE", org).Scan(&archived); err != nil {
		return err
	}
	if _, err := lockBuildTarget(ctx, tx, app); err != nil {
		return err
	}
	op, err := readManagedDeployment(ctx, tx, org, app, operation)
	if err != nil {
		return err
	}
	job, err := readBuildJob(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := run(tx, op, job, archived); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ClaimBuildJob(ctx context.Context, id string) (BuildJob, error) {
	return s.claimBuildJob(ctx, id, nil)
}

func (s *Store) ClaimBuildJobForConfig(ctx context.Context, id, config string) (BuildJob, error) {
	return s.claimBuildJob(ctx, id, &config)
}

func (s *Store) claimBuildJob(ctx context.Context, id string, config *string) (BuildJob, error) {
	var out BuildJob
	err := s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, job BuildJob, archived bool) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('remote-build-pool',0))"); err != nil {
			return err
		}
		if job.State != "queued" || op.State != "running" || op.expired || archived {
			return ErrStateConflict
		}
		if config != nil {
			var expected string
			if err := tx.QueryRow(ctx, "SELECT COALESCE(to_jsonb(app_build_sources)->>'build_config_sha256','') FROM app_build_sources WHERE operation_id=$1", op.ID).Scan(&expected); err != nil {
				return err
			}
			if expected != *config {
				return ErrStateConflict
			}
		}
		if err := reconcileBuildSource(ctx, tx, job.Organization, archived, op); err != nil {
			return err
		}
		var eligible bool
		if err := tx.QueryRow(ctx, `SELECT o.state='running' AND j.deadline>clock_timestamp()
AND NOT EXISTS(SELECT 1 FROM app_build_jobs other WHERE other.org_id=j.org_id AND other.state IN ('leased','lost'))
AND (SELECT count(*) FROM app_build_jobs WHERE state IN ('leased','lost'))<2
FROM app_build_jobs j JOIN app_managed_deployments o USING(operation_id) WHERE j.job_id=$1`, id).Scan(&eligible); err != nil {
			return err
		}
		if !eligible {
			return ErrStateConflict
		}
		lease := newOrgID("blw_")
		if _, err := tx.Exec(ctx, `UPDATE app_build_jobs SET state='leased',fence=fence+1,lease_hash=$2,
lease_until=LEAST(deadline,clock_timestamp()+interval '30 seconds'),updated_at=clock_timestamp() WHERE job_id=$1`, id, hashKey(lease)); err != nil {
			return err
		}
		var err error
		out, err = readBuildJob(ctx, tx, id)
		if err != nil {
			return err
		}
		out.Lease = lease
		_, err = tx.Exec(ctx, "UPDATE app_managed_deployments SET reason='executor_leased',updated_at=clock_timestamp() WHERE operation_id=$1", op.ID)
		return err
	})
	return out, err
}

func (s *Store) RenewBuildJob(ctx context.Context, id string, fence int64, lease string) error {
	if len(lease) != 68 {
		return ErrUnauthorized
	}
	return s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, job BuildJob, archived bool) error {
		if archived || op.State != "running" || op.RevisionID != "" || op.expired || job.State != "leased" || job.Fence != fence {
			return ErrStateConflict
		}
		if err := reconcileBuildSource(ctx, tx, job.Organization, archived, op); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
UPDATE app_build_jobs j SET lease_until=LEAST(j.deadline,clock_timestamp()+interval '30 seconds'),updated_at=clock_timestamp()
FROM app_managed_deployments o WHERE j.job_id=$1 AND j.fence=$2 AND j.lease_hash=$3
AND j.lease_until>clock_timestamp() AND j.deadline>clock_timestamp() AND o.operation_id=j.operation_id AND o.state='running'`,
			id, fence, hashKey(lease))
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

// ConfirmBuildJobStopped is an operator assertion about the exact attempt fence.
// Lease expiry alone cannot free the org's executor slot or its source retention pin.
func (s *Store) ConfirmBuildJobStopped(ctx context.Context, id string, fence int64, reason string) error {
	switch reason {
	case "executor_stopped", "source_invalid":
	default:
		return ErrInvalid
	}
	return s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, job BuildJob, _ bool) error {
		if job.Fence != fence || (job.State != "leased" && job.State != "lost" && job.State != "stopped") {
			return ErrStateConflict
		}
		var launchesInstalled bool
		if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_launches') IS NOT NULL").Scan(&launchesInstalled); err != nil {
			return err
		}
		if launchesInstalled {
			if err := refuseUnconfirmedVMStop(ctx, tx, id, fence); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE app_build_launches SET state='stopped',updated_at=clock_timestamp() WHERE job_id=$1 AND fence=$2", id, fence); err != nil {
				return err
			}
		}
		if job.State == "stopped" {
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE app_build_jobs SET state='stopped',lease_hash=NULL,failure_code=$2,updated_at=clock_timestamp() WHERE job_id=$1", id, reason); err != nil {
			return err
		}
		if op.State == "running" && op.RevisionID == "" {
			_, err := finishManagedDeployment(ctx, tx, op, "failed", reason, "", false)
			return err
		}
		return nil
	})
}

func (s *Store) ReconcileBuildJobs(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `SELECT j.job_id FROM app_build_jobs j JOIN app_managed_deployments o USING(operation_id)
WHERE (j.state='leased' AND (j.lease_until<=clock_timestamp() OR j.deadline<=clock_timestamp() OR o.state<>'running' OR o.revision_id<>''))
OR (j.state='queued' AND (j.deadline<=clock_timestamp() OR o.state<>'running'))
ORDER BY j.created_at LIMIT 32`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, job BuildJob, _ bool) error {
			if job.State == "queued" {
				tag, err := tx.Exec(ctx, `UPDATE app_build_jobs SET state='stopped',failure_code='queue_closed',updated_at=clock_timestamp()
WHERE job_id=$1 AND state='queued' AND (deadline<=clock_timestamp() OR $2<>'running')`, id, op.State)
				if err != nil || tag.RowsAffected() == 0 {
					return err
				}
				if op.State == "running" {
					_, err = finishManagedDeployment(ctx, tx, op, "failed", "build_queue_deadline", "", false)
				}
				return err
			}
			// A renewal may have won after the initial candidate read.
			tag, err := tx.Exec(ctx, `UPDATE app_build_jobs SET state='lost',lease_hash=NULL,updated_at=clock_timestamp()
WHERE job_id=$1 AND state='leased' AND (lease_until<=clock_timestamp() OR deadline<=clock_timestamp() OR $2<>'running' OR $3<>'')`, id, op.State, op.RevisionID)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if op.State == "running" && op.RevisionID == "" {
				_, err = finishManagedDeployment(ctx, tx, op, "failed", "executor_lease_lost", "", false)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}
