package appdir

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A prepared worker pulls its revision's image while it downloads the weights (ADR-150) and
// records the pull on the allocation timeline, beside the weight milestones of migration 0036.
const (
	LaunchImagePullStarted = "image_pull_started"
	LaunchImagePulled      = "image_pulled"
	LaunchImagePullFailed  = "image_pull_failed"
)

// Image pull states a worker reports, and the timeline row each one writes.
var imagePullMilestones = map[string]string{
	"started": LaunchImagePullStarted,
	"pulled":  LaunchImagePulled,
	"failed":  LaunchImagePullFailed,
}

// deliveredImage is the image a replica claim on this allocation would carry: the revision's
// verified image with its placement mirror as the pull reference. A mirror that no longer
// matches the verified manifest is left to the claim to refuse; the delivery omits the image.
func deliveredImage(ctx context.Context, tx pgx.Tx, a workerAllocation) (*appspec.ResolvedImage, error) {
	if a.image == nil {
		return nil, nil
	}
	spec, err := appspec.Parse(a.Spec)
	if err != nil {
		return nil, nil
	}
	image, err := placementImage(ctx, tx, a.Allocation, a.Revision, a.image, spec.Image)
	if errors.Is(err, ErrStateConflict) {
		return nil, nil
	}
	return image, err
}

// RecordWorkerImagePull writes the allocation's image pull milestone for state ("started",
// "pulled" or "failed"). Only the allocation's own live worker credential may report, and each
// milestone is kept once: the launch timeline reads the first.
func (s *Store) RecordWorkerImagePull(ctx context.Context, allocation, token, state string) error {
	name, ok := imagePullMilestones[state]
	if !ok {
		return ErrInvalid
	}
	var authorized bool
	err := s.pool.QueryRow(ctx, `
WITH auth AS (
  SELECT a.allocation_id FROM app_allocations a
  JOIN app_worker_enrollment e ON e.allocation_id=a.allocation_id
  WHERE a.allocation_id=$1 AND e.credential_hash=$2 AND e.credential_expires_at>clock_timestamp()
    AND a.state='running' AND a.org_revision_id IS NOT NULL
), written AS (
  INSERT INTO app_allocation_timeline (allocation_id,name)
  SELECT allocation_id,$3 FROM auth
  WHERE NOT EXISTS (SELECT 1 FROM app_allocation_timeline t WHERE t.allocation_id=$1 AND t.name=$3)
  RETURNING 1
)
SELECT EXISTS (SELECT 1 FROM auth)`, allocation, hashKey(token), name).Scan(&authorized)
	if err != nil {
		return err
	}
	if !authorized {
		return ErrUnauthorized
	}
	return nil
}
