package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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
}

// PlacementArtifact is the recorded copy: the immutable identities plus the placement's own
// object reference.
type PlacementArtifact struct {
	RevisionID     string    `json:"revision_id"`
	Placement      string    `json:"placement"`
	Provider       string    `json:"provider"`
	ArtifactSHA256 string    `json:"artifact_sha256"`
	ImageDigest    string    `json:"image_digest"`
	ObjectRef      string    `json:"object_ref"`
	CopiedAt       time.Time `json:"copied_at"`
}

// PlacementStore is one placement's registry and object storage. Credentials live in the
// implementation's process environment; none is passed in or persisted here.
type PlacementStore interface {
	// Copy copies the exact target's bundle and image into the placement and returns its object
	// reference. It must refuse a digest that is not the one named.
	Copy(ctx context.Context, target PlacementTarget) (string, error)
	// SignDownload returns a short-lived URL a worker on this placement can read.
	SignDownload(ctx context.Context, objectRef string, ttl time.Duration) (string, error)
}

// PreparePlacementReport lists the placements that received or already had a copy, and those
// that could not be prepared (which are therefore ineligible for the revision).
type PreparePlacementReport struct {
	Copied  []PlacementArtifact `json:"copied"`
	Missing []string            `json:"missing,omitempty"`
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
		if err != nil || ref == "" {
			report.Missing = append(report.Missing, target.Placement)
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

func (s *Store) placementArtifact(ctx context.Context, revision, placement string) (PlacementArtifact, bool, error) {
	var a PlacementArtifact
	err := s.pool.QueryRow(ctx, `
SELECT revision_id, placement, provider, artifact_sha256, image_digest, object_ref, copied_at
FROM app_placement_artifacts WHERE revision_id=$1 AND placement=$2`, revision, placement).
		Scan(&a.RevisionID, &a.Placement, &a.Provider, &a.ArtifactSHA256, &a.ImageDigest, &a.ObjectRef, &a.CopiedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	return a, err == nil, err
}

func (s *Store) recordPlacementArtifact(ctx context.Context, revision string, target PlacementTarget, ref string) (PlacementArtifact, error) {
	a := PlacementArtifact{
		RevisionID: revision, Placement: target.Placement, Provider: target.Provider,
		ArtifactSHA256: target.ArtifactSHA256, ImageDigest: target.ImageDigest, ObjectRef: ref,
	}
	err := s.pool.QueryRow(ctx, `
INSERT INTO app_placement_artifacts (revision_id, placement, provider, artifact_sha256, image_digest, object_ref)
VALUES ($1,$2,$3,$4,$5,$6) RETURNING copied_at`,
		a.RevisionID, a.Placement, a.Provider, a.ArtifactSHA256, a.ImageDigest, a.ObjectRef).Scan(&a.CopiedAt)
	return a, err
}

// PlacementCopy returns the recorded copy for one placement, or ErrPlacementCopyMissing.
func (s *Store) PlacementCopy(ctx context.Context, revision, placement string) (PlacementArtifact, error) {
	a, found, err := s.placementArtifact(ctx, revision, placement)
	if err != nil {
		return a, err
	}
	if !found {
		return a, ErrPlacementCopyMissing
	}
	return a, nil
}
