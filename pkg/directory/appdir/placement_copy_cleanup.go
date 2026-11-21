package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cleanup of retired revisions' placement copies (P22-B4, ADR-112). A copy may go once its
// revision is neither active nor desired, no allocation of it is open or ended within the
// retention window, and the copy is older than that window. The row is marked first, the
// placement objects and image are deleted (except those another copy still names), then the row
// is removed. A rollback to the revision simply copies it again.

// PlacementDeletion says what of a retired copy may go: KeepObjects and KeepImage mean another
// copy on the placement names the same bundle or image; Blobs are the file digests no other copy
// of the same organization on the placement still lists.
type PlacementDeletion struct {
	KeepObjects  bool
	KeepImage    bool
	Organization string
	Blobs        []string
}

// PlacementCleaner deletes what a placement copy no longer shares.
type PlacementCleaner interface {
	Delete(ctx context.Context, copied PlacementArtifact, deletion PlacementDeletion) error
}

// RetiredPlacementCopies lists up to limit copies on placement that may be deleted, including
// copies whose earlier cleanup was interrupted.
func (s *Store) RetiredPlacementCopies(ctx context.Context, placement string, retention time.Duration, limit int) ([]PlacementArtifact, error) {
	if placement == "" || retention <= 0 || limit < 1 {
		return nil, fmt.Errorf("%w: placement, retention and limit required", ErrInvalid)
	}
	rows, err := s.pool.Query(ctx, `
SELECT p.revision_id, p.placement, p.provider, p.artifact_sha256, p.image_digest, p.object_ref, COALESCE(p.image_ref, ''),
  p.copied_at, p.deleting_at IS NOT NULL
FROM app_placement_artifacts p
JOIN app_org_revisions v ON v.revision_id = p.revision_id
JOIN app_org_revision_state st ON st.org_id = v.org_id AND st.app = v.app
WHERE p.placement = $1
  AND (p.deleting_at IS NOT NULL OR (
    p.revision_id <> st.active_revision_id AND p.revision_id <> st.desired_revision_id
    AND p.copied_at < now() - make_interval(secs => $2::float8)
    AND NOT EXISTS (
      SELECT 1 FROM app_allocations a WHERE a.org_revision_id = p.revision_id
        AND (a.state IN ('intent','running','unknown','terminating') OR a.updated_at > now() - make_interval(secs => $2::float8)))))
ORDER BY p.deleting_at NULLS LAST, p.copied_at
LIMIT $3`, placement, retention.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlacementArtifact, error) {
		var a PlacementArtifact
		err := row.Scan(&a.RevisionID, &a.Placement, &a.Provider, &a.ArtifactSHA256, &a.ImageDigest, &a.ObjectRef,
			&a.ImageRef, &a.CopiedAt, &a.deleting)
		return a, err
	})
}

// markPlacementCopyDeleting rechecks retirement under the revision state's lock, so a concurrent
// rollback either commits first (and the copy stays) or waits until the mark is visible.
func (s *Store) markPlacementCopyDeleting(ctx context.Context, revision, placement string, retention time.Duration) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var current bool
	err = tx.QueryRow(ctx, `
SELECT $1 IN (st.active_revision_id, st.desired_revision_id)
FROM app_org_revisions v JOIN app_org_revision_state st ON st.org_id = v.org_id AND st.app = v.app
WHERE v.revision_id = $1 FOR SHARE OF st`, revision).Scan(&current)
	if err != nil || current {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
UPDATE app_placement_artifacts p SET deleting_at = COALESCE(deleting_at, clock_timestamp())
WHERE p.revision_id = $1 AND p.placement = $2 AND (p.deleting_at IS NOT NULL OR (
  p.copied_at < now() - make_interval(secs => $3::float8) AND NOT EXISTS (
    SELECT 1 FROM app_allocations a WHERE a.org_revision_id = p.revision_id
      AND (a.state IN ('intent','running','unknown','terminating') OR a.updated_at > now() - make_interval(secs => $3::float8)))))`,
		revision, placement, retention.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// placementDeletion works out what of a copy no other copy on the placement still needs.
func (s *Store) placementDeletion(ctx context.Context, copied PlacementArtifact) (PlacementDeletion, error) {
	var d PlacementDeletion
	err := s.pool.QueryRow(ctx, `
SELECT v.org_id,
  EXISTS(SELECT 1 FROM app_placement_artifacts WHERE placement = $1 AND revision_id <> $2 AND object_ref = $3),
  $4 <> '' AND EXISTS(SELECT 1 FROM app_placement_artifacts WHERE placement = $1 AND revision_id <> $2 AND image_ref = $4)
FROM app_org_revisions v WHERE v.revision_id = $2`,
		copied.Placement, copied.RevisionID, copied.ObjectRef, copied.ImageRef).Scan(&d.Organization, &d.KeepObjects, &d.KeepImage)
	if err != nil {
		return d, err
	}
	// File digests of this revision that no other copy of the same organization on the
	// placement lists; their blobs can go.
	rows, err := s.pool.Query(ctx, `
SELECT DISTINCT f->>'sha256' FROM app_org_revisions v, jsonb_array_elements(COALESCE(v.spec->'artifacts'->'files', '[]'::jsonb)) f
WHERE v.revision_id = $2
EXCEPT
SELECT f->>'sha256' FROM app_placement_artifacts p
JOIN app_org_revisions v ON v.revision_id = p.revision_id
CROSS JOIN LATERAL jsonb_array_elements(COALESCE(v.spec->'artifacts'->'files', '[]'::jsonb)) f
WHERE p.placement = $1 AND p.revision_id <> $2 AND v.org_id = $3
ORDER BY 1`, copied.Placement, copied.RevisionID, d.Organization)
	if err != nil {
		return d, err
	}
	d.Blobs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return d, err
}

func (s *Store) forgetPlacementCopy(ctx context.Context, revision, placement string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM app_placement_artifacts WHERE revision_id = $1 AND placement = $2 AND deleting_at IS NOT NULL`,
		revision, placement)
	return err
}

// CleanPlacementCopies deletes up to limit retired copies on one placement and returns how many
// were removed. A failed delete leaves the row marked; a later pass retries it.
func (s *Store) CleanPlacementCopies(ctx context.Context, placement string, cleaner PlacementCleaner, retention time.Duration, limit int) (int, error) {
	if cleaner == nil {
		return 0, errors.New("appdir: placement cleaner required")
	}
	retired, err := s.RetiredPlacementCopies(ctx, placement, retention, limit)
	if err != nil {
		return 0, err
	}
	var removed int
	var failures error
	for _, copied := range retired {
		marked, err := s.markPlacementCopyDeleting(ctx, copied.RevisionID, placement, retention)
		if err != nil || !marked {
			failures = errors.Join(failures, err)
			continue
		}
		deletion, err := s.placementDeletion(ctx, copied)
		if err == nil {
			err = cleaner.Delete(ctx, copied, deletion)
		}
		if err == nil {
			err = s.forgetPlacementCopy(ctx, copied.RevisionID, placement)
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("revision %s on %s: %w", copied.RevisionID, placement, err))
			continue
		}
		removed++
	}
	return removed, failures
}
