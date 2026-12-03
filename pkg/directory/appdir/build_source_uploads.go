package appdir

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

type BuildSourceUploadRequest struct {
	ArchiveSHA256 string `json:"archive_sha256"`
	ArchiveBytes  int64  `json:"archive_bytes"`
}

type BuildSourceUpload struct {
	ID            string               `json:"id"`
	Token         string               `json:"token,omitempty"`
	Organization  string               `json:"organization"`
	OperationID   string               `json:"operation_id"`
	SourceSHA256  string               `json:"source_sha256"`
	ArchiveSHA256 string               `json:"archive_sha256"`
	ArchiveBytes  int64                `json:"archive_bytes"`
	ExpiresAt     time.Time            `json:"expires_at"`
	State         string               `json:"state"`
	Manifest      buildsource.Manifest `json:"-"`
}

const sourceUploadColumns = `u.upload_id,u.org_id,u.operation_id,s.source_sha256,u.archive_sha256,u.archive_bytes,u.expires_at,u.state,s.manifest`

func scanSourceUpload(row pgx.Row) (BuildSourceUpload, error) {
	var upload BuildSourceUpload
	var manifest []byte
	err := row.Scan(&upload.ID, &upload.Organization, &upload.OperationID, &upload.SourceSHA256,
		&upload.ArchiveSHA256, &upload.ArchiveBytes, &upload.ExpiresAt, &upload.State, &manifest)
	if errors.Is(err, pgx.ErrNoRows) {
		return upload, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(manifest, &upload.Manifest)
	}
	return upload, err
}

func (s *Store) BeginBuildSourceUpload(ctx context.Context, token, org, app, id string, request BuildSourceUploadRequest) (BuildSourceUpload, error) {
	hash, err := hex.DecodeString(strings.TrimPrefix(request.ArchiveSHA256, "sha256:"))
	if err != nil || len(hash) != 32 || request.ArchiveSHA256 != "sha256:"+hex.EncodeToString(hash) ||
		request.ArchiveBytes <= 0 || request.ArchiveBytes > buildsource.MaxArchiveBytes {
		return BuildSourceUpload{}, ErrInvalid
	}
	var upload BuildSourceUpload
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		op, err := readManagedDeployment(ctx, tx, org, app, id)
		if err != nil {
			return err
		}
		if err := scopeManagedDeployment(ctx, tx, org, actor, op); err != nil {
			return err
		}
		if op.RevisionID != "" || op.State != "running" || op.expired {
			return ErrOrgConflict
		}
		if err := reconcileBuildSource(ctx, tx, org, false, op); err != nil {
			return err
		}
		// Reconciliation may have fenced the request after actor/target changes.
		op, err = readManagedDeployment(ctx, tx, org, app, id)
		if err != nil {
			return err
		}
		if op.State != "running" {
			return ErrOrgConflict
		}
		var verified string
		if err := tx.QueryRow(ctx, "SELECT verified_upload_id FROM app_build_sources WHERE operation_id=$1", id).Scan(&verified); err != nil {
			return err
		}
		if verified != "" {
			upload, err = scanSourceUpload(tx.QueryRow(ctx, `SELECT `+sourceUploadColumns+`
FROM app_build_source_uploads u JOIN app_build_sources s USING(operation_id) WHERE u.upload_id=$1`, verified))
			if err == nil && (upload.ArchiveSHA256 != request.ArchiveSHA256 || upload.ArchiveBytes != request.ArchiveBytes) {
				return ErrOrgConflict
			}
			return err
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_build_source_uploads
WHERE operation_id=$1 AND state IN ('pending','uploading') AND expires_at>clock_timestamp())`, id).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrOrgConflict
		}
		// A new grant is a separate namespace. Expired attempts can never overwrite it.
		grant := newOrgID("bsu_")
		secret := newOrgID("bsg_")
		if _, err := tx.Exec(ctx, `
INSERT INTO app_build_source_uploads(upload_id,org_id,operation_id,archive_sha256,archive_bytes,token_hash,expires_at)
VALUES($1,$2,$3,$4,$5,$6,LEAST($7,clock_timestamp()+interval '10 minutes'))`,
			grant, org, id, request.ArchiveSHA256, request.ArchiveBytes, hashKey(secret), op.Deadline); err != nil {
			return err
		}
		upload, err = scanSourceUpload(tx.QueryRow(ctx, `SELECT `+sourceUploadColumns+`
FROM app_build_source_uploads u JOIN app_build_sources s USING(operation_id) WHERE u.upload_id=$1`, grant))
		upload.Token = secret
		return err
	})
	return upload, err
}

// sourceUploadTx serializes grant consumption/completion with org archive, cancellation
// and target mutation. A grant is restricted to its own operation and archive.
func (s *Store) sourceUploadTx(ctx context.Context, id, token string, run func(pgx.Tx, managedDeployment, BuildSourceUpload) error) error {
	if len(token) != 68 || !strings.HasPrefix(token, "bsg_") {
		return ErrUnauthorized
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var org, app, operation string
	err = tx.QueryRow(ctx, `SELECT u.org_id,o.app,u.operation_id FROM app_build_source_uploads u
JOIN app_managed_deployments o ON o.operation_id=u.operation_id
WHERE u.upload_id=$1 AND u.token_hash=$2`, id, hashKey(token)).Scan(&org, &app, &operation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	var archived bool
	if err := tx.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE", org).Scan(&archived); err != nil {
		return err
	}
	op, err := readManagedDeployment(ctx, tx, org, app, operation)
	if err != nil {
		return err
	}
	if archived || op.State != "running" || op.RevisionID != "" || op.expired {
		return ErrOrgConflict
	}
	if err := reconcileBuildSource(ctx, tx, org, archived, op); err != nil {
		return err
	}
	op, err = readManagedDeployment(ctx, tx, org, app, operation)
	if err != nil {
		return err
	}
	if op.State != "running" {
		return ErrOrgConflict
	}
	upload, err := scanSourceUpload(tx.QueryRow(ctx, `SELECT `+sourceUploadColumns+`
FROM app_build_source_uploads u JOIN app_build_sources s USING(operation_id)
WHERE u.upload_id=$1 AND u.token_hash=$2 AND u.expires_at>clock_timestamp() AND u.cleaned_at IS NULL FOR UPDATE OF u`, id, hashKey(token)))
	if errors.Is(err, ErrNotFound) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if err := run(tx, op, upload); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ClaimBuildSourceUpload(ctx context.Context, id, token string) (BuildSourceUpload, error) {
	var out BuildSourceUpload
	err := s.sourceUploadTx(ctx, id, token, func(tx pgx.Tx, _ managedDeployment, upload BuildSourceUpload) error {
		if upload.State != "pending" {
			return ErrOrgConflict
		}
		_, err := tx.Exec(ctx, "UPDATE app_build_source_uploads SET state='uploading',updated_at=clock_timestamp() WHERE upload_id=$1", id)
		out = upload
		out.State = "uploading"
		return err
	})
	return out, err
}

func (s *Store) CompleteBuildSourceUpload(ctx context.Context, id, token string, verified bool) error {
	return s.sourceUploadTx(ctx, id, token, func(tx pgx.Tx, op managedDeployment, upload BuildSourceUpload) error {
		if upload.State != "uploading" {
			return ErrOrgConflict
		}
		state := "failed"
		if verified {
			state = "verified"
			tag, err := tx.Exec(ctx, "UPDATE app_build_sources SET verified_upload_id=$2 WHERE operation_id=$1 AND verified_upload_id=''", op.ID, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrOrgConflict
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO app_build_jobs(job_id,operation_id,org_id,upload_id,deadline)
VALUES('bld_'||substr($1,5),$1,$2,$3,LEAST($4,clock_timestamp()+interval '30 minutes'))`,
				op.ID, upload.Organization, upload.ID, op.Deadline); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE app_managed_deployments SET reason='awaiting_executor',updated_at=clock_timestamp() WHERE operation_id=$1", op.ID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "UPDATE app_build_source_uploads SET state=$2,updated_at=clock_timestamp() WHERE upload_id=$1", id, state)
		return err
	})
}

func (s *Store) CleanupBuildSourceUploads(ctx context.Context, remove func(string) error) error {
	rows, err := s.pool.Query(ctx, `SELECT u.upload_id FROM app_build_source_uploads u
JOIN app_managed_deployments o ON o.operation_id=u.operation_id
WHERE u.cleaned_at IS NULL AND u.expires_at<=clock_timestamp()-interval '1 hour'
AND (u.state<>'verified' OR (o.state<>'running' AND o.updated_at<=clock_timestamp()-interval '24 hours'))
AND NOT EXISTS(SELECT 1 FROM app_build_jobs j WHERE j.operation_id=u.operation_id AND j.state IN ('leased','lost'))
ORDER BY u.created_at LIMIT 32`)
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
		if _, err := s.pool.Exec(ctx, "UPDATE app_build_source_uploads SET cleaned_at=clock_timestamp() WHERE upload_id=$1", id); err != nil {
			return err
		}
	}
	return nil
}
