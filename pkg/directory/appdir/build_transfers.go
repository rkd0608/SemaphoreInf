package appdir

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/buildexport"
)

type BuildTransfer struct {
	ID            string    `json:"id"`
	JobID         string    `json:"job_id"`
	AttemptID     string    `json:"attempt_id"`
	Fence         int64     `json:"fence"`
	ExpiresAt     time.Time `json:"expires_at"`
	SourceToken   string    `json:"source_token,omitempty"`
	OutputToken   string    `json:"output_token,omitempty"`
	State         string    `json:"state"`
	ArchiveSHA256 string    `json:"archive_sha256,omitempty"`
	ArchiveBytes  int64     `json:"archive_bytes,omitempty"`
}

const buildTransferColumns = "transfer_id,job_id,attempt_id,fence,expires_at,state,archive_sha256,archive_bytes"

func scanBuildTransfer(row pgx.Row) (BuildTransfer, error) {
	var transfer BuildTransfer
	err := row.Scan(&transfer.ID, &transfer.JobID, &transfer.AttemptID, &transfer.Fence, &transfer.ExpiresAt, &transfer.State, &transfer.ArchiveSHA256, &transfer.ArchiveBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return transfer, ErrNotFound
	}
	return transfer, err
}

func (s *Store) CreateBuildTransfer(ctx context.Context, request BuildPublicationRequest) (BuildTransfer, error) {
	var transfer BuildTransfer
	_, err := s.buildPublicationTx(ctx, request, func(tx pgx.Tx, op managedDeployment, job BuildJob, pub *BuildPublication) error {
		id, source, output := newOrgID("btx_"), newOrgID("bts_"), newOrgID("bto_")
		var err error
		transfer, err = scanBuildTransfer(tx.QueryRow(ctx, `
INSERT INTO app_build_transfers(transfer_id,attempt_id,job_id,fence,source_hash,output_hash,expires_at)
VALUES($1,$2,$3,$4,$5,$6,LEAST($7::timestamptz,$8::timestamptz))
ON CONFLICT (attempt_id) DO NOTHING RETURNING `+buildTransferColumns,
			id, pub.AttemptID, job.ID, job.Fence, hashKey(source), hashKey(output), op.Deadline, job.Deadline))
		if errors.Is(err, ErrNotFound) {
			// Readback recovers identity after a lost response without issuing
			// another live pair of credentials.
			transfer, err = scanBuildTransfer(tx.QueryRow(ctx, "SELECT "+buildTransferColumns+" FROM app_build_transfers WHERE attempt_id=$1", pub.AttemptID))
			return err
		}
		if err == nil {
			transfer.SourceToken, transfer.OutputToken = source, output
		}
		return err
	})
	if err == nil && transfer.ID == "" {
		err = ErrStateConflict
	}
	return transfer, err
}

func (s *Store) guestBuildTransfer(ctx context.Context, id, token, purpose string,
	run func(pgx.Tx, BuildTransfer, BuildJob) error) error {
	prefix := "bts_"
	if purpose == "output" {
		prefix = "bto_"
	}
	if len(token) != 68 || !strings.HasPrefix(token, prefix) {
		return ErrUnauthorized
	}
	var idOfJob string
	err := s.pool.QueryRow(ctx, `
SELECT job_id FROM app_build_transfers WHERE transfer_id=$1
AND CASE WHEN $3='output' THEN output_hash ELSE source_hash END=$2`, id, hashKey(token), purpose).Scan(&idOfJob)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	return s.buildJobTx(ctx, idOfJob, func(tx pgx.Tx, op managedDeployment, job BuildJob, archived bool) error {
		transfer, err := scanBuildTransfer(tx.QueryRow(ctx, "SELECT "+buildTransferColumns+`
FROM app_build_transfers WHERE transfer_id=$1 AND expires_at>clock_timestamp() AND cleaned_at IS NULL`, id))
		if errors.Is(err, ErrNotFound) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		attempt, err := readBuildExecution(ctx, tx, job.ID, transfer.Fence)
		if err != nil {
			return err
		}
		if attempt.AttemptID != transfer.AttemptID || transfer.Fence != job.Fence {
			return ErrStateConflict
		}
		if err := validateLiveBuildAttempt(ctx, tx, op, job, archived, attempt, ""); err != nil {
			return err
		}
		return run(tx, transfer, job)
	})
}

func (s *Store) ReadBuildTransferSource(ctx context.Context, id, token string) (BuildTransfer, BuildJob, error) {
	var transfer BuildTransfer
	var job BuildJob
	err := s.guestBuildTransfer(ctx, id, token, "source", func(_ pgx.Tx, current BuildTransfer, active BuildJob) error {
		transfer, job = current, active
		return nil
	})
	return transfer, job, err
}

func (s *Store) ClaimBuildTransferOutput(ctx context.Context, id, token, sha256 string, size int64) (BuildTransfer, error) {
	if !buildexport.ValidArchiveIdentity(sha256, size) {
		return BuildTransfer{}, ErrInvalid
	}
	var out BuildTransfer
	err := s.guestBuildTransfer(ctx, id, token, "output", func(tx pgx.Tx, transfer BuildTransfer, _ BuildJob) error {
		if transfer.State != "waiting" {
			return ErrStateConflict
		}
		var err error
		out, err = scanBuildTransfer(tx.QueryRow(ctx, `
UPDATE app_build_transfers SET state='receiving',archive_sha256=$2,archive_bytes=$3
WHERE transfer_id=$1 RETURNING `+buildTransferColumns, id, sha256, size))
		return err
	})
	return out, err
}

func (s *Store) CompleteBuildTransferOutput(ctx context.Context, id, token string, stored bool) error {
	return s.guestBuildTransfer(ctx, id, token, "output", func(tx pgx.Tx, transfer BuildTransfer, _ BuildJob) error {
		if transfer.State != "receiving" {
			return ErrStateConflict
		}
		state := "failed"
		if stored {
			state = "stored"
		}
		_, err := tx.Exec(ctx, "UPDATE app_build_transfers SET state=$2 WHERE transfer_id=$1", id, state)
		return err
	})
}

func (s *Store) BuildTransferOutput(ctx context.Context, job, id string) (BuildTransfer, error) {
	return scanBuildTransfer(s.pool.QueryRow(ctx, "SELECT "+buildTransferColumns+`
FROM app_build_transfers WHERE transfer_id=$1 AND job_id=$2 AND state='stored' AND cleaned_at IS NULL`, id, job))
}

func (s *Store) CleanupBuildTransfers(ctx context.Context, remove func(string) error) error {
	rows, err := s.pool.Query(ctx, `
SELECT t.transfer_id FROM app_build_transfers t JOIN app_build_jobs j USING(job_id)
JOIN app_managed_deployments o USING(operation_id)
WHERE t.cleaned_at IS NULL AND t.expires_at<=clock_timestamp()-interval '1 hour'
AND (t.state<>'stored' OR (o.state<>'running' AND o.updated_at<=clock_timestamp()-interval '24 hours'))
AND j.state NOT IN ('leased','lost')
ORDER BY t.expires_at LIMIT 32`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := remove(id); err != nil {
			return err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE app_build_transfers SET cleaned_at=clock_timestamp() WHERE transfer_id=$1", id); err != nil {
			return err
		}
	}
	return nil
}
