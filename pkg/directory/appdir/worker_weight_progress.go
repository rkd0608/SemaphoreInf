package appdir

import (
	"context"
	"time"
)

// maxWeightBytes bounds a reported weight total: 1 PiB.
const maxWeightBytes int64 = 1 << 50

// WeightProgress is how far a worker's weight download has come.
type WeightProgress struct {
	DownloadedBytes int64     `json:"downloaded_bytes"`
	TotalBytes      int64     `json:"total_bytes"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// RecordWorkerWeightProgress stores a worker's download progress. Only the allocation's own live
// worker credential, after its grants were issued and before it verified the weights, may report.
func (s *Store) RecordWorkerWeightProgress(ctx context.Context, allocation, token string, downloaded, total int64) error {
	if total <= 0 || total > maxWeightBytes || downloaded < 0 || downloaded > total {
		return ErrInvalid
	}
	tag, err := s.pool.Exec(ctx, `
UPDATE app_allocations a SET weights_downloaded_bytes=GREATEST(COALESCE(a.weights_downloaded_bytes,0),$3),
 weights_total_bytes=$4,weights_progress_at=clock_timestamp()
FROM app_worker_enrollment e
WHERE a.allocation_id=$1 AND e.allocation_id=a.allocation_id AND e.credential_hash=$2
  AND e.credential_expires_at>clock_timestamp() AND e.artifact_grants_issued_at IS NOT NULL
  AND e.artifact_verified_at IS NULL AND a.state='running'`, allocation, hashKey(token), downloaded, total)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrUnauthorized
	}
	return nil
}
