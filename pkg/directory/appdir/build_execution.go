package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
)

var ErrBuildExecutionUnknown = errors.New("executor outcome requires reconciliation")

// BuildExecutor operates on a stable attempt identity. Start is admitted once.
// Stop must fence a delayed Start before reporting stopped. Missing or pending
// provider state is unknown until that termination guarantee is established.
type BuildExecutor interface {
	Start(context.Context, BuildJob, string) (BuildExecutionObservation, error)
	Inspect(context.Context, string) (BuildExecutionObservation, error)
	Stop(context.Context, string) (BuildExecutionObservation, error)
}

type BuildExecutionObservation struct {
	AttemptID string
	State     string // running, stopped, unknown
	Handle    string // opaque provider identity, never a credential
}

type BuildExecution struct {
	JobID     string `json:"job_id"`
	Fence     int64  `json:"fence"`
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
	Handle    string `json:"provider_handle,omitempty"`
}

func readBuildExecution(ctx context.Context, tx pgx.Tx, id string, fence int64) (BuildExecution, error) {
	var attempt BuildExecution
	err := tx.QueryRow(ctx, `SELECT job_id,fence,attempt_id,state,provider_handle
FROM app_build_launches WHERE job_id=$1 AND fence=$2`, id, fence).
		Scan(&attempt.JobID, &attempt.Fence, &attempt.AttemptID, &attempt.State, &attempt.Handle)
	if errors.Is(err, pgx.ErrNoRows) {
		return attempt, ErrNotFound
	}
	return attempt, err
}

// prepareBuildExecution durably consumes launch admission before Start is called.
// Repeating after a lost response returns inspect/stop work, never another Start.
func (s *Store) prepareBuildExecution(ctx context.Context, id string, fence int64, lease string) (attempt BuildExecution, job BuildJob, start, stop bool, err error) {
	err = s.buildJobTx(ctx, id, func(tx pgx.Tx, op managedDeployment, current BuildJob, archived bool) error {
		if current.Fence != fence {
			return ErrStateConflict
		}
		job = current
		existing, readErr := readBuildExecution(ctx, tx, id, fence)
		if readErr != nil && !errors.Is(readErr, ErrNotFound) {
			return readErr
		}
		if readErr == nil && existing.State == "stopped" {
			attempt = existing
			return nil
		}
		if op.State == "running" && op.RevisionID == "" && !archived && !op.expired {
			if err := reconcileBuildSource(ctx, tx, current.Organization, archived, op); err != nil {
				return err
			}
		}
		var live bool
		if err := tx.QueryRow(ctx, `SELECT j.state='leased' AND j.lease_hash=$2
AND j.lease_until>clock_timestamp() AND j.deadline>clock_timestamp()
AND o.state='running' AND o.revision_id='' AND o.deadline>clock_timestamp() AND NOT $3
FROM app_build_jobs j JOIN app_managed_deployments o USING(operation_id) WHERE j.job_id=$1`,
			id, hashKey(lease), archived).Scan(&live); err != nil {
			return err
		}
		if readErr == nil {
			attempt = existing
			if !live || existing.State == "stop_requested" {
				stop = true
				_, err := tx.Exec(ctx, "UPDATE app_build_launches SET state='stop_requested',updated_at=clock_timestamp() WHERE job_id=$1", id)
				attempt.State = "stop_requested"
				return err
			}
			return nil
		}
		if !live || len(lease) != 68 {
			return ErrStateConflict
		}
		attempt = BuildExecution{JobID: id, Fence: fence, AttemptID: fmt.Sprintf("%s-f%d", id, fence), State: "launching"}
		_, err := tx.Exec(ctx, `INSERT INTO app_build_launches(job_id,fence,attempt_id,state)
VALUES($1,$2,$3,'launching')`, id, fence, attempt.AttemptID)
		start = err == nil
		return err
	})
	return
}

func (s *Store) recordBuildObservation(ctx context.Context, prior BuildExecution, observation BuildExecutionObservation, stopping bool) (BuildExecution, error) {
	if observation.AttemptID != prior.AttemptID || len(observation.Handle) > 256 ||
		strings.IndexFunc(observation.Handle, unicode.IsControl) >= 0 {
		return prior, ErrBuildExecutionUnknown
	}
	switch observation.State {
	case "running", "stopped", "unknown":
	default:
		return prior, ErrBuildExecutionUnknown
	}
	if stopping && observation.State != "stopped" {
		return prior, ErrBuildExecutionUnknown
	}
	var out BuildExecution
	err := s.buildJobTx(ctx, prior.JobID, func(tx pgx.Tx, op managedDeployment, job BuildJob, _ bool) error {
		if job.Fence != prior.Fence {
			return ErrStateConflict
		}
		current, err := readBuildExecution(ctx, tx, prior.JobID, prior.Fence)
		if err != nil {
			return err
		}
		if current.State == "stopped" || (current.State == "stop_requested" && observation.State != "stopped") {
			out = current
			return nil
		}
		if current.Handle != "" && observation.Handle != "" && observation.Handle != current.Handle {
			return ErrBuildExecutionUnknown
		}
		if observation.State == "running" && (op.State != "running" || job.State != "leased") {
			return ErrStateConflict
		}
		if observation.State == "running" {
			var live bool
			if err := tx.QueryRow(ctx, "SELECT lease_until>clock_timestamp() AND deadline>clock_timestamp() FROM app_build_jobs WHERE job_id=$1", job.ID).Scan(&live); err != nil {
				return err
			}
			if !live {
				return ErrStateConflict
			}
		}
		handle := observation.Handle
		if handle == "" {
			handle = current.Handle
		}
		_, err = tx.Exec(ctx, `UPDATE app_build_launches SET state=$2,provider_handle=$3,updated_at=clock_timestamp()
WHERE job_id=$1 AND fence=$4`, prior.JobID, observation.State, handle, prior.Fence)
		if err != nil {
			return err
		}
		out, err = readBuildExecution(ctx, tx, prior.JobID, prior.Fence)
		return err
	})
	if err == nil && out.State == "stopped" {
		err = s.ConfirmBuildJobStopped(ctx, prior.JobID, prior.Fence, "executor_stopped")
	}
	return out, err
}

// ReconcileBuildExecution advances a trusted adapter once. Source verification occurs
// before the admitted Start. External calls run outside database transactions.
func (s *Store) ReconcileBuildExecution(ctx context.Context, id string, fence int64, lease string, executor BuildExecutor, verify func(BuildJob) error) (BuildExecution, error) {
	if executor == nil || verify == nil {
		return BuildExecution{}, ErrInvalid
	}
	attempt, job, start, stop, err := s.prepareBuildExecution(ctx, id, fence, lease)
	if err != nil || attempt.State == "stopped" {
		// A crash may have committed the observation before releasing the job.
		if err == nil {
			err = s.ConfirmBuildJobStopped(ctx, id, fence, "executor_stopped")
		}
		return attempt, err
	}
	var observation BuildExecutionObservation
	switch {
	case stop:
		observation, err = executor.Stop(ctx, attempt.AttemptID)
	case start:
		if err := verify(job); err != nil {
			_, settleErr := s.recordBuildObservation(ctx, attempt, BuildExecutionObservation{AttemptID: attempt.AttemptID, State: "stopped"}, false)
			if settleErr != nil {
				return attempt, settleErr
			}
			return attempt, ErrInvalid
		}
		// Revalidate lease, actor and parent after potentially slow source verification.
		if err := s.RenewBuildJob(ctx, id, fence, lease); err != nil {
			// No Start was called by this sole admitted writer.
			_, settleErr := s.recordBuildObservation(ctx, attempt, BuildExecutionObservation{AttemptID: attempt.AttemptID, State: "stopped"}, false)
			return attempt, errors.Join(err, settleErr)
		}
		observation, err = executor.Start(ctx, job, attempt.AttemptID)
	default:
		observation, err = executor.Inspect(ctx, attempt.AttemptID)
	}
	if err != nil {
		// Preserve stop intent if a late Start/Inspect reports an uncertain response.
		_, _ = s.recordBuildObservation(ctx, attempt, BuildExecutionObservation{AttemptID: attempt.AttemptID, State: "unknown"}, false)
		return attempt, ErrBuildExecutionUnknown
	}
	out, err := s.recordBuildObservation(ctx, attempt, observation, stop)
	if err == nil && observation.State == "unknown" {
		err = ErrBuildExecutionUnknown
	}
	return out, err
}
