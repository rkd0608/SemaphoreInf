package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Placement-scoped artifact copies (P22-B4, ADR-112). Preparation copies the revision's verified
// bundle and image digest once to every allowed placement; a worker reads only its own
// placement's copy, so a Nebius worker never holds an AWS endpoint or credential.

// ErrPlacementCopyMissing means a placement has no copy of the revision, so it is not eligible.
var ErrPlacementCopyMissing = errors.New("appdir: revision has no artifact copy on that placement")

// PlacementTarget is one placement a revision may run on.
type PlacementTarget struct {
	Placement string
	Provider  string
	// ArtifactSHA256 and ImageDigest are the revision's exact verified identities.
	ArtifactSHA256 string
	ImageDigest    string
	// Organization, App and Manifest locate the revision's verified bundle in the platform store.
	Organization string
	App          string
	Manifest     appspec.ArtifactManifest
	// SourceImage is the revision's pinned image reference, the source of a registry mirror.
	SourceImage string
}

// PlacementArtifact is the recorded copy: the immutable identities plus the placement's own
// object reference.
type PlacementArtifact struct {
	RevisionID     string `json:"revision_id"`
	Placement      string `json:"placement"`
	Provider       string `json:"provider"`
	ArtifactSHA256 string `json:"artifact_sha256"`
	ImageDigest    string `json:"image_digest"`
	ObjectRef      string `json:"object_ref"`
	// ImageRef is the placement registry's copy of the image, pinned to ImageDigest; empty when
	// the placement pulls from the platform registry.
	ImageRef string    `json:"image_ref,omitempty"`
	CopiedAt time.Time `json:"copied_at"`
	// deleting means cleanup has started; the copy is not usable and is not copied again until
	// the row is gone.
	deleting bool
}

// PlacementCopyResult is where a placement holds its copy of the bundle and, when it mirrors
// images, of the image.
type PlacementCopyResult struct {
	ObjectRef string
	ImageRef  string
}

// PlacementStore is one placement's registry and object storage. Credentials live in the
// implementation's process environment; none is passed in or persisted here. Worker download
// grants are signed by the placement's own object store (see BundlePlacementStore).
type PlacementStore interface {
	// Copy copies the exact target's bundle and image into the placement and returns their
	// placement references. It must refuse a digest that is not the one named.
	Copy(ctx context.Context, target PlacementTarget) (PlacementCopyResult, error)
}

// PreparePlacementReport lists the placements that received or already had a copy, and those
// that could not be prepared (which are therefore ineligible for the revision).
type PreparePlacementReport struct {
	Copied  []PlacementArtifact `json:"copied"`
	Missing []string            `json:"missing,omitempty"`
	// Failures holds why each missing placement's store refused the copy. It is for operator
	// logs only: store errors name endpoints and buckets, so it is never sent to clients.
	Failures map[string]error `json:"-"`
}

// Failure returns why one placement is missing: its store's error, or a generic refusal.
func (r PreparePlacementReport) Failure(placement string) error {
	if err := r.Failures[placement]; err != nil {
		return err
	}
	return errors.New("placement store did not accept the copy")
}

// withFailure returns the report with one more missing placement and its cause.
func (r PreparePlacementReport) withFailure(placement string, cause error) PreparePlacementReport {
	failures := make(map[string]error, len(r.Failures)+1)
	for k, v := range r.Failures {
		failures[k] = v
	}
	failures[placement] = cause
	r.Failures = failures
	r.Missing = append(append([]string(nil), r.Missing...), placement)
	return r
}

// PreparePlacementArtifacts copies the revision once per allowed placement. A placement whose
// copy cannot be made is reported missing and does not block the others; allocation refuses it.
func (s *Store) PreparePlacementArtifacts(ctx context.Context, stores map[string]PlacementStore, revision string, targets []PlacementTarget) (PreparePlacementReport, error) {
	if revision == "" {
		return PreparePlacementReport{}, fmt.Errorf("%w: revision required", ErrInvalid)
	}
	var report PreparePlacementReport
	for _, target := range targets {
		if target.Placement == "" || target.Provider == "" || target.ArtifactSHA256 == "" || target.ImageDigest == "" {
			return report, fmt.Errorf("%w: incomplete placement target", ErrInvalid)
		}
		existing, found, err := s.placementArtifact(ctx, revision, target.Placement)
		if err != nil {
			return report, err
		}
		if found && existing.deleting {
			report.Missing = append(report.Missing, target.Placement)
			continue
		}
		if found {
			if existing.ArtifactSHA256 != target.ArtifactSHA256 || existing.ImageDigest != target.ImageDigest ||
				existing.Provider != target.Provider {
				// A revision is immutable; a different identity is a different revision.
				return report, ErrStateConflict
			}
			report.Copied = append(report.Copied, existing)
			continue
		}
		store := stores[target.Placement]
		if store == nil {
			report.Missing = append(report.Missing, target.Placement)
			continue
		}
		ref, err := store.Copy(ctx, target)
		if cause := copyRefusal(ref, err, target); cause != nil {
			report = report.withFailure(target.Placement, cause)
			continue
		}
		recorded, err := s.recordPlacementArtifact(ctx, revision, target, ref)
		if err != nil {
			return report, err
		}
		report.Copied = append(report.Copied, recorded)
	}
	return report, nil
}

// copyRefusal returns why a store's copy result is unusable, or nil when it may be recorded.
func copyRefusal(ref PlacementCopyResult, err error, target PlacementTarget) error {
	switch {
	case err != nil:
		return err
	case ref.ObjectRef == "":
		return errors.New("placement store returned no object reference")
	case ref.ImageRef != "" && !strings.HasSuffix(ref.ImageRef, "@"+target.ImageDigest):
		return fmt.Errorf("placement store mirrored image %q, not digest %s", ref.ImageRef, target.ImageDigest)
	}
	return nil
}

func (s *Store) placementArtifact(ctx context.Context, revision, placement string) (PlacementArtifact, bool, error) {
	var a PlacementArtifact
	err := s.pool.QueryRow(ctx, `
SELECT revision_id, placement, provider, artifact_sha256, image_digest, object_ref, COALESCE(image_ref, ''), copied_at,
  deleting_at IS NOT NULL
FROM app_placement_artifacts WHERE revision_id=$1 AND placement=$2`, revision, placement).
		Scan(&a.RevisionID, &a.Placement, &a.Provider, &a.ArtifactSHA256, &a.ImageDigest, &a.ObjectRef, &a.ImageRef, &a.CopiedAt,
			&a.deleting)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	return a, err == nil, err
}

func (s *Store) recordPlacementArtifact(ctx context.Context, revision string, target PlacementTarget, ref PlacementCopyResult) (PlacementArtifact, error) {
	a := PlacementArtifact{
		RevisionID: revision, Placement: target.Placement, Provider: target.Provider,
		ArtifactSHA256: target.ArtifactSHA256, ImageDigest: target.ImageDigest, ObjectRef: ref.ObjectRef, ImageRef: ref.ImageRef,
	}
	err := s.pool.QueryRow(ctx, `
INSERT INTO app_placement_artifacts (revision_id, placement, provider, artifact_sha256, image_digest, object_ref, image_ref)
VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,'')) ON CONFLICT (revision_id, placement) DO NOTHING RETURNING copied_at`,
		a.RevisionID, a.Placement, a.Provider, a.ArtifactSHA256, a.ImageDigest, a.ObjectRef, a.ImageRef).Scan(&a.CopiedAt)
	if !errors.Is(err, pgx.ErrNoRows) {
		return a, err
	}
	// Another controller recorded the same placement first (after a lease change both may copy).
	// The row stands if it names the same identities.
	existing, found, err := s.placementArtifact(ctx, revision, target.Placement)
	if err != nil || !found {
		return a, errors.Join(err, ErrStateConflict)
	}
	if existing.ArtifactSHA256 != a.ArtifactSHA256 || existing.ImageDigest != a.ImageDigest || existing.Provider != a.Provider {
		return a, ErrStateConflict
	}
	return existing, nil
}

// PlacementCopy returns the recorded copy for one placement, or ErrPlacementCopyMissing.
func (s *Store) PlacementCopy(ctx context.Context, revision, placement string) (PlacementArtifact, error) {
	a, found, err := s.placementArtifact(ctx, revision, placement)
	if err != nil {
		return a, err
	}
	if !found || a.deleting {
		return a, ErrPlacementCopyMissing
	}
	return a, nil
}

// WorkerPlacementCopy returns the catalog placement a worker's allocation was made on and that
// placement's copy of the allocation's revision, if one is recorded. An empty placement means
// the worker reads the platform store. Requires migrations 0067 and 0068.
func (s *Store) WorkerPlacementCopy(ctx context.Context, allocation string) (string, *PlacementArtifact, error) {
	var placement, revision *string
	err := s.pool.QueryRow(ctx, `SELECT catalog_placement, org_revision_id FROM app_allocations WHERE allocation_id = $1`, allocation).
		Scan(&placement, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	if err != nil || placement == nil || revision == nil {
		return "", nil, err
	}
	copied, err := s.PlacementCopy(ctx, *revision, *placement)
	if errors.Is(err, ErrPlacementCopyMissing) {
		return *placement, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return *placement, &copied, nil
}
