package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var ErrArtifactUnprepared = errors.New("appdir: exact revision artifacts have not been prepared")

type ArtifactPreparationJob struct {
	ID             string     `json:"id"`
	Token          string     `json:"token,omitempty"`
	ExpiresAt      time.Time  `json:"expires_at"`
	PreparedAt     *time.Time `json:"prepared_at,omitempty"`
	Organization   string     `json:"organization"`
	App            string     `json:"app"`
	Revision       string     `json:"revision"`
	SpecSHA256     string     `json:"spec_sha256"`
	ArtifactSHA256 string     `json:"artifact_sha256"`
}

type preparedArtifactRevision struct {
	Spec           json.RawMessage
	SpecSHA256     string
	ArtifactSHA256 string
	Image          *appspec.ResolvedImage
	SecretVersions []string
}

// artifactRevision locks organization, app and revision state in deployment order. All
// preparation and allocation decisions recheck the current release in their own transaction.
func artifactRevision(ctx context.Context, tx pgx.Tx, org, app, revision string) (preparedArtifactRevision, error) {
	var v preparedArtifactRevision
	var archived bool
	err := tx.QueryRow(ctx, `SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR SHARE`, org).Scan(&archived)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && archived) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	var active bool
	err = tx.QueryRow(ctx, `SELECT state='active' FROM app_registry WHERE tenant_id=$1 AND app=$2 FOR SHARE`, org, app).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !active) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	err = tx.QueryRow(ctx, `
SELECT v.spec,v.spec_sha256,v.resolved_image,v.secret_versions
FROM app_org_revision_state s JOIN app_org_revisions v ON v.org_id=s.org_id AND v.app=s.app
WHERE s.org_id=$1 AND s.app=$2 AND v.revision_id=$3
  AND v.revision_id IN (s.active_revision_id,s.desired_revision_id) AND s.admission_mode<>'suspended'
FOR SHARE OF s`, org, app, revision).Scan(&v.Spec, &v.SpecSHA256, &v.Image, &v.SecretVersions)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	spec, err := appspec.Parse(v.Spec)
	if err != nil || spec.Name != app || v.Image == nil {
		return v, ErrArtifactUnprepared
	}
	digest, err := spec.Digest()
	if err != nil || digest != v.SpecSHA256 || v.Image.ValidateFor(spec.Image) != nil {
		return v, ErrArtifactUnprepared
	}
	if spec.Artifacts != nil {
		v.ArtifactSHA256, err = spec.Artifacts.Digest()
	}
	return v, err
}

// EnrollArtifactPreparation is called only by the trusted operator API. An expired,
// unfinished job can be replaced. A finished revision keeps its original result.
func (s *Store) EnrollArtifactPreparation(ctx context.Context, org, app, revision string) (ArtifactPreparationJob, error) {
	return s.enrollArtifactPreparation(ctx, org, app, revision, false)
}

// EnsureArtifactPreparation reuses a completed receipt for the exact eligible
// revision. A live unfinished job still owns its grants and enrollment.
func (s *Store) EnsureArtifactPreparation(ctx context.Context, org, app, revision string) (ArtifactPreparationJob, error) {
	return s.enrollArtifactPreparation(ctx, org, app, revision, true)
}

func (s *Store) enrollArtifactPreparation(ctx context.Context, org, app, revision string, reuse bool) (ArtifactPreparationJob, error) {
	job := ArtifactPreparationJob{
		ID: newOrgID("prep_"), Token: newOrgID("apj_"), Organization: org, App: app, Revision: revision,
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactPreparationJob{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	v, err := artifactRevision(ctx, tx, org, app, revision)
	if err != nil {
		return ArtifactPreparationJob{}, err
	}
	if v.ArtifactSHA256 == "" {
		return ArtifactPreparationJob{}, ErrArtifactUnprepared
	}
	job.SpecSHA256, job.ArtifactSHA256 = v.SpecSHA256, v.ArtifactSHA256
	if reuse {
		reused, err := reusePreparedArtifacts(ctx, tx, &job)
		if err != nil {
			return ArtifactPreparationJob{}, err
		}
		if reused {
			return job, tx.Commit(ctx)
		}
	}
	err = tx.QueryRow(ctx, `
INSERT INTO app_org_artifact_preparation (org_id,app,revision_id,job_id,token_hash,spec_sha256,artifact_sha256,expires_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+interval '20 minutes')
ON CONFLICT (org_id,app,revision_id) DO UPDATE SET
 job_id=EXCLUDED.job_id, token_hash=EXCLUDED.token_hash, expires_at=EXCLUDED.expires_at, grants_issued_at=NULL
WHERE app_org_artifact_preparation.prepared_at IS NULL AND app_org_artifact_preparation.expires_at<=clock_timestamp()
RETURNING expires_at`, org, app, revision, job.ID, hashKey(job.Token), job.SpecSHA256, job.ArtifactSHA256).Scan(&job.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) && reuse {
		job.Token = ""
		err = tx.QueryRow(ctx, `
SELECT job_id,expires_at,prepared_at FROM app_org_artifact_preparation
WHERE org_id=$1 AND app=$2 AND revision_id=$3 AND spec_sha256=$4 AND artifact_sha256=$5
  AND prepared_at IS NOT NULL`, org, app, revision, job.SpecSHA256, job.ArtifactSHA256).
			Scan(&job.ID, &job.ExpiresAt, &job.PreparedAt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactPreparationJob{}, ErrStateConflict
	}
	if err != nil {
		return ArtifactPreparationJob{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ArtifactPreparationJob{}, err
	}
	return job, nil
}

// reusePreparedArtifacts records the revision as prepared, without a new job, when another
// revision of the same app already verified the same artifact manifest. Objects live under
// release-artifacts/{org}/{app}/{artifact digest}/, so both revisions read the very objects that
// were verified; a revision that changed only env or command no longer downloads its weights
// again. A live unfinished job for the revision keeps its ownership.
func reusePreparedArtifacts(ctx context.Context, tx pgx.Tx, job *ArtifactPreparationJob) (bool, error) {
	var prepared time.Time
	err := tx.QueryRow(ctx, `
INSERT INTO app_org_artifact_preparation
 (org_id,app,revision_id,job_id,token_hash,spec_sha256,artifact_sha256,expires_at,grants_issued_at,prepared_at)
SELECT $1,$2,$3,$4,$5,$6,$7,clock_timestamp(),clock_timestamp(),clock_timestamp()
WHERE EXISTS(SELECT 1 FROM app_org_artifact_preparation
 WHERE org_id=$1 AND app=$2 AND revision_id<>$3 AND artifact_sha256=$7 AND prepared_at IS NOT NULL)
ON CONFLICT (org_id,app,revision_id) DO UPDATE SET
 job_id=EXCLUDED.job_id, token_hash=EXCLUDED.token_hash, expires_at=EXCLUDED.expires_at,
 grants_issued_at=EXCLUDED.grants_issued_at, prepared_at=EXCLUDED.prepared_at, failure_reason='', retry_at=NULL
WHERE app_org_artifact_preparation.prepared_at IS NULL AND app_org_artifact_preparation.expires_at<=clock_timestamp()
 AND app_org_artifact_preparation.spec_sha256=EXCLUDED.spec_sha256
 AND app_org_artifact_preparation.artifact_sha256=EXCLUDED.artifact_sha256
RETURNING prepared_at`, job.Organization, job.App, job.Revision, job.ID, hashKey(newOrgID("apj_")),
		job.SpecSHA256, job.ArtifactSHA256).Scan(&prepared)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	job.Token, job.ExpiresAt, job.PreparedAt = "", prepared, &prepared
	return true, nil
}

func (s *Store) ArtifactPreparationInput(ctx context.Context, id, token string) (ArtifactPreparationJob, json.RawMessage, error) {
	return s.artifactPreparation(ctx, id, token, nil, false)
}

func (s *Store) MarkArtifactPreparationGrantsIssued(ctx context.Context, id, token string) error {
	_, _, err := s.artifactPreparation(ctx, id, token, nil, true)
	return err
}

type ArtifactPreparationResult struct {
	SpecSHA256     string `json:"spec_sha256"`
	ArtifactSHA256 string `json:"artifact_sha256"`
}

func (s *Store) CompleteArtifactPreparation(ctx context.Context, id, token string, result ArtifactPreparationResult) error {
	_, _, err := s.artifactPreparation(ctx, id, token, &result, false)
	return err
}

func (s *Store) artifactPreparation(ctx context.Context, id, token string, result *ArtifactPreparationResult, issued bool) (ArtifactPreparationJob, json.RawMessage, error) {
	var job ArtifactPreparationJob
	if len(token) != 68 || !strings.HasPrefix(token, "apj_") {
		return job, nil, ErrUnauthorized
	}
	job.ID = id
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return job, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	hash := hashKey(token)
	err = tx.QueryRow(ctx, `
SELECT org_id,app,revision_id FROM app_org_artifact_preparation WHERE job_id=$1 AND token_hash=$2`, id, hash).
		Scan(&job.Organization, &job.App, &job.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, nil, ErrUnauthorized
	}
	if err != nil {
		return job, nil, err
	}
	v, err := artifactRevision(ctx, tx, job.Organization, job.App, job.Revision)
	if err != nil {
		return job, nil, err
	}
	var prepared, granted bool
	err = tx.QueryRow(ctx, `
SELECT spec_sha256,artifact_sha256,expires_at,prepared_at IS NOT NULL,grants_issued_at IS NOT NULL
FROM app_org_artifact_preparation WHERE job_id=$1 AND token_hash=$2 AND expires_at>clock_timestamp() FOR UPDATE`, id, hash).
		Scan(&job.SpecSHA256, &job.ArtifactSHA256, &job.ExpiresAt, &prepared, &granted)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, nil, ErrUnauthorized
	}
	if err != nil {
		return job, nil, err
	}
	if job.SpecSHA256 != v.SpecSHA256 || job.ArtifactSHA256 != v.ArtifactSHA256 {
		return job, nil, ErrStateConflict
	}
	if result == nil {
		if prepared {
			return job, nil, ErrStateConflict
		}
		if issued {
			if _, err := tx.Exec(ctx, `UPDATE app_org_artifact_preparation SET grants_issued_at=COALESCE(grants_issued_at,clock_timestamp()) WHERE job_id=$1`, id); err != nil {
				return job, nil, err
			}
		}
	} else {
		if !granted || result.SpecSHA256 != v.SpecSHA256 || result.ArtifactSHA256 != v.ArtifactSHA256 {
			return job, nil, ErrStateConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE app_org_artifact_preparation SET prepared_at=COALESCE(prepared_at,clock_timestamp()) WHERE job_id=$1`, id); err != nil {
			return job, nil, err
		}
	}
	return job, v.Spec, tx.Commit(ctx)
}

// ArtifactPreparationLease is how long one grant of a preparation job's authority lasts.
const ArtifactPreparationLease = 20 * time.Minute

// RenewArtifactPreparation extends the caller's live, unfinished preparation lease to
// ArtifactPreparationLease from now (ADR-141 amendment 2). The caller renews only while its
// download makes progress, so a stalled preparer still lapses and another may take over. A lease
// that already expired is never revived: its job may have a new owner.
func (s *Store) RenewArtifactPreparation(ctx context.Context, id, token string) (time.Time, error) {
	if len(token) != 68 || !strings.HasPrefix(token, "apj_") {
		return time.Time{}, ErrUnauthorized
	}
	var expires time.Time
	err := s.pool.QueryRow(ctx, `
UPDATE app_org_artifact_preparation SET expires_at=clock_timestamp()+make_interval(secs=>$3)
WHERE job_id=$1 AND token_hash=$2 AND prepared_at IS NULL AND expires_at>clock_timestamp()
RETURNING expires_at`, id, hashKey(token), ArtifactPreparationLease.Seconds()).Scan(&expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrUnauthorized
	}
	return expires, err
}

// ReleaseArtifactPreparation revokes only the caller's unfinished preparation token.
// No version is deleted and no other preparation's authority can be changed.
func (s *Store) ReleaseArtifactPreparation(ctx context.Context, id, token string) error {
	_, err := s.pool.Exec(ctx, `UPDATE app_org_artifact_preparation SET expires_at=clock_timestamp()
 WHERE job_id=$1 AND token_hash=$2 AND prepared_at IS NULL`, id, hashKey(token))
	return err
}
