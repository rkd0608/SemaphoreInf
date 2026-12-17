package appdir

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxArtifactPreparationAttempts bounds automatic preparation of one revision. After the last
// failed attempt the revision reports preparation "failed" with its reason until it is redeployed
// or an operator enrolls a job by hand.
const MaxArtifactPreparationAttempts = 3

// PendingArtifactPreparation is a revision whose weights no one has prepared yet.
type PendingArtifactPreparation struct {
	Organization, App, Revision string
	Attempts                    int
}

// PendingArtifactPreparations lists active or desired revisions that declare weights and have
// no prepared receipt, no live job and attempts left. The job row itself is the lease, so
// several API hosts may scan at once: only one can enroll a live job for a revision.
func (s *Store) PendingArtifactPreparations(ctx context.Context) ([]PendingArtifactPreparation, error) {
	rows, err := s.pool.Query(ctx, `
SELECT v.org_id,v.app,v.revision_id,COALESCE(p.attempts,0)
FROM app_org_revision_state st
JOIN app_org_revisions v ON v.org_id=st.org_id AND v.app=st.app
 AND v.revision_id IN (st.active_revision_id,st.desired_revision_id)
JOIN app_registry r ON r.tenant_id=v.org_id AND r.app=v.app AND r.state='active'
JOIN app_organizations o ON o.org_id=v.org_id AND o.archive_requested_at IS NULL
LEFT JOIN app_org_artifact_preparation p ON p.org_id=v.org_id AND p.app=v.app AND p.revision_id=v.revision_id
WHERE st.admission_mode<>'suspended'
  AND v.spec->'artifacts' IS NOT NULL AND v.spec->'artifacts'<>'null'::jsonb
  AND (p.job_id IS NULL OR (p.prepared_at IS NULL AND p.expires_at<=clock_timestamp()
       AND p.attempts<$1 AND COALESCE(p.retry_at,'-infinity')<=clock_timestamp()))
ORDER BY v.org_id,v.app,v.revision_id
LIMIT 32`, MaxArtifactPreparationAttempts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PendingArtifactPreparation, error) {
		var p PendingArtifactPreparation
		err := row.Scan(&p.Organization, &p.App, &p.Revision, &p.Attempts)
		return p, err
	})
}

// RecordArtifactPreparationFailure counts one failed automatic attempt. A retryable failure
// waits attempts*30s; a permanent one uses up the remaining attempts at once. A prepared
// revision is never touched.
func (s *Store) RecordArtifactPreparationFailure(ctx context.Context, org, app, revision, reason string, retry bool) error {
	if reason == "" || len(reason) > 64 {
		return ErrInvalid
	}
	_, err := s.pool.Exec(ctx, `UPDATE app_org_artifact_preparation SET
 attempts=CASE WHEN $5 THEN attempts+1 ELSE $6 END,
 failure_reason=$4,
 retry_at=CASE WHEN $5 THEN clock_timestamp()+make_interval(secs=>(attempts+1)*30) ELSE NULL END
WHERE org_id=$1 AND app=$2 AND revision_id=$3 AND prepared_at IS NULL`, org, app, revision, reason, retry, MaxArtifactPreparationAttempts)
	return err
}

// artifactPreparationRetryWait is how long the scanner skips a revision whose attempt failed
// before any job row existed to record it.
func ArtifactPreparationRetryWait(attempts int) time.Duration {
	return time.Duration(attempts+1) * 30 * time.Second
}
