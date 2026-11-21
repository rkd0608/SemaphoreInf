package appdir

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appartifact"
)

// ErrPlacementTargetMismatch means a copy request named another provider, an unpinned image or
// an artifact digest that differs from the bundle's manifest.
var ErrPlacementTargetMismatch = errors.New("appdir: placement target does not match the revision")

var pinnedImageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// BundlePlacementStore copies a verified bundle from the platform object store into one
// placement's own S3-compatible store (ADR-112). Target is built by the caller from the
// placement's endpoint and credentials only; it never receives the platform store's client.
// With Images set, the revision's image is also mirrored into the placement registry under the
// same digest; without it the placement's workers pull from the platform registry.
type BundlePlacementStore struct {
	Provider string
	Source   *appartifact.ObjectStore
	Target   *appartifact.ObjectStore
	Images   ImageMirror
}

// ImageMirror copies a digest-pinned image into a placement registry and returns the placement
// reference (see pkg/imagemirror).
type ImageMirror interface {
	Mirror(ctx context.Context, source string) (string, error)
}

// Copy implements PlacementStore.
func (b BundlePlacementStore) Copy(ctx context.Context, target PlacementTarget) (PlacementCopyResult, error) {
	var out PlacementCopyResult
	if b.Source == nil || b.Target == nil || b.Provider == "" {
		return out, errors.New("appdir: placement store is not configured")
	}
	if target.Provider != b.Provider || !pinnedImageDigest.MatchString(target.ImageDigest) {
		return out, ErrPlacementTargetMismatch
	}
	if b.Images != nil && !strings.HasSuffix(target.SourceImage, "@"+target.ImageDigest) {
		return out, ErrPlacementTargetMismatch
	}
	digest, err := target.Manifest.Digest()
	if err != nil {
		return out, fmt.Errorf("placement manifest: %w", err)
	}
	if strings.TrimPrefix(target.ArtifactSHA256, "sha256:") != digest {
		return out, ErrPlacementTargetMismatch
	}
	if b.Images != nil {
		image, err := b.Images.Mirror(ctx, target.SourceImage)
		if err != nil {
			return out, fmt.Errorf("mirror image to %s: %w", target.Placement, err)
		}
		if !strings.HasSuffix(image, "@"+target.ImageDigest) {
			return out, ErrPlacementTargetMismatch
		}
		out.ImageRef = image
	}
	ref, err := b.Source.CopyBundle(ctx, b.Target, target.Organization, target.App, target.Manifest)
	if err != nil {
		return out, fmt.Errorf("copy bundle to %s: %w", target.Placement, err)
	}
	out.ObjectRef = ref
	return out, nil
}

// imageDeleter removes a mirrored image from a placement registry (see pkg/imagemirror).
type imageDeleter interface {
	Delete(ctx context.Context, mirrored string) error
}

var _ PlacementCleaner = BundlePlacementStore{}

// Delete implements PlacementCleaner: it removes the copy's mirrored image, bundle receipt and
// unshared file blobs from this placement.
func (b BundlePlacementStore) Delete(ctx context.Context, copied PlacementArtifact, d PlacementDeletion) error {
	if b.Target == nil || copied.Provider != b.Provider {
		return ErrPlacementTargetMismatch
	}
	if !d.KeepImage && copied.ImageRef != "" {
		deleter, ok := b.Images.(imageDeleter)
		if !ok {
			return errors.New("appdir: placement has no registry to delete the mirrored image from")
		}
		if err := deleter.Delete(ctx, copied.ImageRef); err != nil {
			return err
		}
	}
	if !d.KeepObjects {
		if err := b.Target.DeleteBundle(ctx, copied.ObjectRef); err != nil {
			return fmt.Errorf("delete bundle on %s: %w", copied.Placement, err)
		}
	}
	// Blobs go after the bundle receipt, so a bundle never names a deleted blob while usable.
	for _, digest := range d.Blobs {
		if err := b.Target.DeleteBlob(ctx, d.Organization, digest); err != nil {
			return fmt.Errorf("delete blob on %s: %w", copied.Placement, err)
		}
	}
	return nil
}
