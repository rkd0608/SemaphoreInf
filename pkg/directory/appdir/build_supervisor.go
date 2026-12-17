package appdir

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// BuildWork contains no lease secrets. A restarted supervisor cleans up expired
// attempts; it cannot adopt or repeat an admitted guest command.
type BuildWork struct {
	ID           string
	Fence        int64
	State        string
	LeaseExpired bool
}

type ManagedBuildPreparation struct {
	OperationID, Organization, App, Revision string
	Deadline                                 time.Time
	Attempt                                  int
}

func (s *Store) PendingManagedBuildPreparations(ctx context.Context) ([]ManagedBuildPreparation, error) {
	rows, err := s.pool.Query(ctx, `SELECT o.operation_id,o.org_id,o.app,o.revision_id,o.deadline
FROM app_managed_deployments o JOIN app_build_sources s USING(operation_id)
WHERE o.state='running' AND o.revision_id<>'' AND o.deadline>clock_timestamp()
AND o.preparation_attempts<3 AND COALESCE(o.preparation_retry_at,'-infinity')<=clock_timestamp() AND COALESCE(o.preparation_lease_until,'-infinity')<=clock_timestamp()
AND s.hosted AND s.spec->'artifacts' IS NOT NULL AND s.spec->'artifacts'<>'null'::jsonb
AND NOT EXISTS(SELECT 1 FROM app_org_artifact_preparation p WHERE p.org_id=o.org_id AND p.app=o.app AND p.revision_id=o.revision_id AND p.prepared_at IS NOT NULL)
ORDER BY o.created_at LIMIT 32`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ManagedBuildPreparation, error) {
		var w ManagedBuildPreparation
		err := row.Scan(&w.OperationID, &w.Organization, &w.App, &w.Revision, &w.Deadline)
		return w, err
	})
}

func (s *Store) ManagedBuildPreparationLive(ctx context.Context, id string) (bool, error) {
	var live bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_org_artifact_preparation WHERE job_id=$1 AND expires_at>clock_timestamp())", id).Scan(&live)
	return live, err
}

func (s *Store) BuildPublicationSpec(ctx context.Context, request BuildPublicationRequest) (json.RawMessage, error) {
	var raw json.RawMessage
	_, err := s.buildPublicationTx(ctx, request, func(tx pgx.Tx, op managedDeployment, _ BuildJob, _ *BuildPublication) error {
		return tx.QueryRow(ctx, "SELECT spec FROM app_build_sources WHERE operation_id=$1", op.ID).Scan(&raw)
	})
	return raw, err
}

func (s *Store) AuthorizeBuildService(ctx context.Context, token, org string) error {
	return s.orgTx(ctx, token, org, OrgWriteDeploy, false, func(pgx.Tx, orgActor) error { return nil })
}

func (s *Store) PendingBuildWork(ctx context.Context, config string) ([]BuildWork, error) {
	// Same terminal retention as source/exports; unresolved cleanup keeps logs.
	if _, err := s.pool.Exec(ctx, `DELETE FROM app_build_logs l USING app_build_jobs j,app_managed_deployments o
WHERE l.job_id=j.job_id AND j.operation_id=o.operation_id AND j.state='stopped'
AND o.state<>'running' AND o.updated_at<clock_timestamp()-interval '24 hours'`); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT j.job_id,j.fence,j.state,COALESCE(j.lease_until<=clock_timestamp(),true) FROM app_build_jobs j JOIN app_build_sources s USING(operation_id)
 WHERE j.state IN ('queued','leased','lost') AND COALESCE(to_jsonb(s)->>'build_config_sha256','')=$1 ORDER BY j.created_at LIMIT 32`, config)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildWork, error) {
		var w BuildWork
		err := row.Scan(&w.ID, &w.Fence, &w.State, &w.LeaseExpired)
		return w, err
	})
}

type BuildLog struct {
	Sequence int64  `json:"sequence"`
	Content  []byte `json:"content"`
}

// AppendBuildLog is called only by the trusted supervisor's private SSH stream.
// It is lease-fenced, bounded, and idempotent for an exact sequence/content pair.
func (s *Store) AppendBuildLog(ctx context.Context, id string, fence int64, lease string, log BuildLog) error {
	if len(log.Content) == 0 || len(log.Content) > 4096 || log.Sequence < 0 || len(lease) != 68 {
		return ErrInvalid
	}
	return s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, job BuildJob, archived bool) error {
		if job.Fence != fence {
			return ErrStateConflict
		}
		attempt, err := readBuildExecution(ctx, tx, id, fence)
		if err != nil {
			return err
		}
		if err := validateLiveBuildAttempt(ctx, tx, op, job, archived, attempt, hashKey(lease)); err != nil {
			return err
		}
		var existing []byte
		err = tx.QueryRow(ctx, "SELECT content FROM app_build_logs WHERE job_id=$1 AND sequence=$2", id, log.Sequence).Scan(&existing)
		if err == nil {
			if bytes.Equal(existing, log.Content) {
				return nil
			}
			return ErrStateConflict
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var next, total int64
		if err := tx.QueryRow(ctx, "SELECT count(*),COALESCE(sum(octet_length(content)),0) FROM app_build_logs WHERE job_id=$1", id).Scan(&next, &total); err != nil {
			return err
		}
		if log.Sequence != next || total+int64(len(log.Content)) > 10<<20 {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, "INSERT INTO app_build_logs(job_id,sequence,content) VALUES($1,$2,$3)", id, log.Sequence, log.Content)
		return err
	})
}

func (s *Store) ManagedBuildLogs(ctx context.Context, token, org, app, id string, after int64) ([]BuildLog, error) {
	if after < -1 {
		return nil, ErrInvalid
	}
	logs := []BuildLog{}
	err := s.orgTx(ctx, token, org, OrgReadLogs, false, func(tx pgx.Tx, actor orgActor) error {
		op, err := readManagedDeployment(ctx, tx, org, app, id)
		if err != nil {
			return err
		}
		if err := scopeManagedDeployment(ctx, tx, org, actor, op); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT l.sequence,l.content FROM app_build_logs l JOIN app_build_jobs j USING(job_id)
   WHERE j.operation_id=$1 AND l.sequence>$2 ORDER BY l.sequence LIMIT 16`, id, after)
		if err != nil {
			return err
		}
		logs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildLog, error) {
			var l BuildLog
			err := row.Scan(&l.Sequence, &l.Content)
			return l, err
		})
		return err
	})
	return logs, err
}

func (s *Store) FailBuildJob(ctx context.Context, id string, fence int64, lease string) error {
	return s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, job BuildJob, _ bool) error {
		if job.Fence != fence || len(lease) != 68 {
			return ErrStateConflict
		}
		var valid bool
		if err := tx.QueryRow(ctx, "SELECT lease_hash=$2 FROM app_build_jobs WHERE job_id=$1", id, hashKey(lease)).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrStateConflict
		}
		if _, err := tx.Exec(ctx, "UPDATE app_build_jobs SET state='lost',lease_hash=NULL WHERE job_id=$1", id); err != nil {
			return err
		}
		if op.State == "running" && op.RevisionID == "" {
			_, err := finishManagedDeployment(ctx, tx, op, "failed", "build_failed", "", false)
			return err
		}
		return nil
	})
}

// ClaimManagedBuildPreparation fences concurrent API instances and interrupted attempts.
// A lease is bounded to twenty minutes; a restarted process cannot adopt its scratch or token.
func (s *Store) ClaimManagedBuildPreparation(ctx context.Context, w ManagedBuildPreparation) (ManagedBuildPreparation, error) {
	err := s.pool.QueryRow(ctx, `UPDATE app_managed_deployments SET preparation_attempts=preparation_attempts+1,
 preparation_reason='',preparation_retry_at=NULL,preparation_lease_until=LEAST(deadline,clock_timestamp()+interval '20 minutes')
 WHERE operation_id=$1 AND state='running' AND deadline>clock_timestamp() AND preparation_attempts<3
 AND COALESCE(preparation_retry_at,'-infinity')<=clock_timestamp() AND COALESCE(preparation_lease_until,'-infinity')<=clock_timestamp()
 RETURNING preparation_attempts,preparation_lease_until`, w.OperationID).Scan(&w.Attempt, &w.Deadline)
	return w, err
}

// RenewManagedBuildPreparation extends a live preparation claim by twenty minutes, never past the
// operation's deadline, for the attempt that holds it. A lapsed claim is not revived.
func (s *Store) RenewManagedBuildPreparation(ctx context.Context, w ManagedBuildPreparation) (time.Time, error) {
	var until time.Time
	err := s.pool.QueryRow(ctx, `UPDATE app_managed_deployments
 SET preparation_lease_until=LEAST(deadline,clock_timestamp()+interval '20 minutes'),updated_at=clock_timestamp()
 WHERE operation_id=$1 AND state='running' AND preparation_attempts=$2 AND preparation_lease_until>clock_timestamp()
 RETURNING preparation_lease_until`, w.OperationID, w.Attempt).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrStateConflict
	}
	return until, err
}

func (s *Store) FinishManagedBuildPreparation(ctx context.Context, w ManagedBuildPreparation, reason string, retry bool) error {
	switch reason {
	case "", "preparation_authority", "preparation_input", "preparation_grants", "preparation_scratch", "preparation_space", "preparation_download", "preparation_digest", "preparation_completion", "preparation_interrupted":
	default:
		return ErrInvalid
	}
	_, err := s.pool.Exec(ctx, `UPDATE app_managed_deployments SET preparation_reason=$3,
 preparation_attempts=CASE WHEN $3<>'' AND NOT $4 THEN 3 ELSE preparation_attempts END,
 preparation_retry_at=CASE WHEN $3<>'' AND $4 THEN clock_timestamp()+make_interval(secs=>preparation_attempts*30) ELSE NULL END,
 preparation_lease_until=NULL,updated_at=clock_timestamp()
 WHERE operation_id=$1 AND state='running' AND preparation_attempts=$2 AND preparation_lease_until IS NOT NULL`, w.OperationID, w.Attempt, reason, retry)
	return err
}

func (s *Store) ManagedBuildPreparationActive(ctx context.Context, id string) (bool, error) {
	var active bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_managed_deployments WHERE operation_id=$1 AND state='running' AND deadline>clock_timestamp() AND preparation_lease_until>clock_timestamp())`, id).Scan(&active)
	return active, err
}
