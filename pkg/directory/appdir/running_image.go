package appdir

import (
	"context"
	"errors"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// RunningImageReporter records the image a starting or recycling replica's container was
// created from (ADR-112). The control plane refuses readiness unless it is the revision's
// verified image (migration 0069).
type RunningImageReporter interface {
	RecordRunningImage(ctx context.Context, m Member, replicaID, image string) error
}

var _ RunningImageReporter = PreparedWorkerDirectory{}

var runningImageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// RecordRunningImage stores this epoch's report for its own starting or recycling replica. A
// digest that is not the revision's config or manifest digest is refused here as well as at
// readiness, so a wrong image is visible at once rather than as a stalled start.
func (d PreparedWorkerDirectory) RecordRunningImage(ctx context.Context, m Member, id, image string) error {
	if !runningImageDigest.MatchString(image) {
		return ErrStateConflict
	}
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas r SET running_image=$4, updated_at=now()
FROM app_allocations a JOIN app_org_revisions v ON v.revision_id = a.org_revision_id
WHERE r.replica_id=$1 AND r.agent_id=$2 AND r.agent_epoch=$3 AND r.state IN ('starting','recycling')
  AND a.allocation_id = r.agent_id AND a.org_revision_id = r.org_revision_id AND v.resolved_image IS NOT NULL
  AND $4 IN (v.resolved_image->>'config_digest', split_part(v.resolved_image->>'reference', '@', 2))`,
			id, m.ID, m.Epoch, image)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

// placementImage returns the image a worker's claim carries: the revision's verified image,
// with its placement's registry mirror as the pull reference when one is recorded (ADR-112).
// The mirror must carry the verified manifest digest. A directory without migrations 0068, 0070
// and 0071 has no mirrors.
func placementImage(ctx context.Context, tx pgx.Tx, allocation, revision string, image *appspec.ResolvedImage, source string) (*appspec.ResolvedImage, error) {
	if image == nil {
		return nil, nil
	}
	var mirrors bool
	if err := tx.QueryRow(ctx, `
SELECT count(*) = 3 FROM information_schema.columns
WHERE table_schema = current_schema() AND ((table_name = 'app_placement_artifacts' AND column_name IN ('image_ref', 'deleting_at'))
   OR (table_name = 'app_allocations' AND column_name = 'catalog_placement'))`).Scan(&mirrors); err != nil || !mirrors {
		return image, err
	}
	var ref *string
	err := tx.QueryRow(ctx, `
SELECT p.image_ref FROM app_allocations a
JOIN app_placement_artifacts p ON p.revision_id = a.org_revision_id AND p.placement = a.catalog_placement
WHERE a.allocation_id = $1 AND a.org_revision_id = $2 AND p.deleting_at IS NULL`, allocation, revision).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && ref == nil) {
		return image, nil
	}
	if err != nil {
		return nil, err
	}
	mirrored := *image
	mirrored.PullReference = *ref
	if mirrored.ValidateFor(source) != nil {
		return nil, ErrStateConflict
	}
	return &mirrored, nil
}
