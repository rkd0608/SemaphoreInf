package appdir

import (
	"context"
	"time"
)

const ArtifactImportHistoryRetention = 7 * 24 * time.Hour

// PruneArtifactImportHistory bounds both steps independently. Expired, unleased
// work loses source URLs and quota reservations; running live leases stay fenced.
// Terminal metadata may go after retention. It is not an artifact deletion grant.
func (s *Store) PruneArtifactImportHistory(ctx context.Context, retention time.Duration, limit int) (int, error) {
	if retention < 24*time.Hour || retention > 90*24*time.Hour || limit < 1 || limit > 1000 {
		return 0, ErrInvalid
	}
	_, err := s.pool.Exec(ctx, `WITH expired AS (
 SELECT job_id FROM app_artifact_imports
 WHERE deadline<=clock_timestamp() AND (state='queued' OR (state IN ('running','cancelling') AND lease_until<=clock_timestamp()))
 ORDER BY deadline LIMIT $1 FOR UPDATE SKIP LOCKED)
UPDATE app_artifact_imports j SET state=CASE WHEN j.state='cancelling' THEN 'cancelled' ELSE 'failed' END,
 failure_code=CASE WHEN j.state='cancelling' THEN '' ELSE 'import_expired' END,
 request=NULL,lease_hash=NULL,lease_until=NULL,updated_at=clock_timestamp()
FROM expired WHERE j.job_id=expired.job_id`, limit)
	if err != nil {
		return 0, err
	}
	tag, err := s.pool.Exec(ctx, `WITH retired AS (
 SELECT job_id FROM app_artifact_imports
 WHERE state IN ('succeeded','failed','cancelled') AND request IS NULL AND lease_hash IS NULL
  AND updated_at<clock_timestamp()-make_interval(secs=>$1::float8)
 ORDER BY updated_at LIMIT $2 FOR UPDATE SKIP LOCKED)
DELETE FROM app_artifact_imports j USING retired WHERE j.job_id=retired.job_id`, retention.Seconds(), limit)
	return int(tag.RowsAffected()), err
}
