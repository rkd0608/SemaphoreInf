package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A placement with its own artifact store (ADR-112) receives a copy of a revision's bundle
// before its first worker there. The copy runs in the background: until it is recorded the
// placement is unavailable for the revision, so the fleet places elsewhere or records why the
// revision waits. A placement without a store reads the platform store, as before.

// placementCopyTimeout bounds one background copy; a later pass retries a failed one.
const placementCopyTimeout = 2 * time.Hour

// errPlacementCopyPending is the placement block reason while a copy is missing or running.
var errPlacementCopyPending = fmt.Errorf("%w: artifact copy to the placement is not ready", ErrPlacementUnavailable)

// errPlacementCopyRefused is the client-facing cause when a placement store refused a copy.
var errPlacementCopyRefused = errors.New("placement store did not accept the copy")

// placementTarget reads what a revision's copy to one placement must contain. ok is false when
// the revision has no artifact bundle, so nothing needs copying.
func (s *Store) placementTarget(ctx context.Context, revision, placement, provider string) (PlacementTarget, bool, error) {
	var org, app string
	var rawSpec []byte
	var resolved *appspec.ResolvedImage
	err := s.pool.QueryRow(ctx, `SELECT org_id, app, spec, resolved_image FROM app_org_revisions WHERE revision_id=$1`, revision).
		Scan(&org, &app, &rawSpec, &resolved)
	if errors.Is(err, pgx.ErrNoRows) {
		return PlacementTarget{}, false, ErrNotFound
	}
	if err != nil {
		return PlacementTarget{}, false, err
	}
	var spec appspec.Spec
	if err := json.Unmarshal(rawSpec, &spec); err != nil {
		return PlacementTarget{}, false, fmt.Errorf("revision %s spec: %w", revision, err)
	}
	if spec.Artifacts == nil {
		return PlacementTarget{}, false, nil
	}
	digest, err := spec.Artifacts.Digest()
	if err != nil {
		return PlacementTarget{}, false, fmt.Errorf("revision %s manifest: %w", revision, err)
	}
	image := spec.Image
	if resolved != nil && resolved.Reference != "" {
		image = resolved.Reference
	}
	_, imageDigest, pinned := strings.Cut(image, "@")
	if !pinned || !pinnedImageDigest.MatchString(imageDigest) {
		return PlacementTarget{}, false, fmt.Errorf("revision %s image is not pinned to a digest", revision)
	}
	return PlacementTarget{
		Placement: placement, Provider: provider, ArtifactSHA256: digest, ImageDigest: imageDigest,
		Organization: org, App: app, Manifest: *spec.Artifacts, SourceImage: image,
	}, true, nil
}

// placementReady reports whether the revision may start on the placement. It starts a
// background copy when the placement has a store and no recorded copy.
func (f *Fleet) placementReady(ctx context.Context, pl Placement, revision string) (bool, error) {
	if pl.Artifacts == nil {
		return true, nil
	}
	store := pl.Allocator.cfg.Store
	if _, err := store.PlacementCopy(ctx, revision, pl.Name); err == nil {
		return true, nil
	} else if !errors.Is(err, ErrPlacementCopyMissing) {
		return false, err
	}
	target, needed, err := store.placementTarget(ctx, revision, pl.Name, pl.Provider)
	if err != nil || !needed {
		return !needed && err == nil, err
	}
	key := coolKey(pl.Name, revision)
	f.mu.Lock()
	if f.copying[key] {
		f.mu.Unlock()
		return false, nil
	}
	f.copying[key] = true
	f.mu.Unlock()
	started := f.now()
	// Say the copy exists: a placement skipped for a running copy is silent otherwise, and
	// a slow first mirror (docker.io → placement registry through the controller) is a
	// legitimate wait an operator must be able to see (R7 2026-11-23 starved invisibly).
	f.Logger.Info("placement artifact copy started", "placement", pl.Name, "revision", revision)
	f.copies.Go(func() {
		defer func() {
			f.mu.Lock()
			delete(f.copying, key)
			f.mu.Unlock()
		}()
		copyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), placementCopyTimeout)
		defer cancel()
		unlock := f.lockPlacementStore(pl.Name)
		defer unlock()
		report, err := store.PreparePlacementArtifacts(copyCtx, map[string]PlacementStore{pl.Name: pl.Artifacts}, revision, []PlacementTarget{target})
		// The block reason reaches the organization; the store's own cause stays in this log.
		blockReason := err
		if err == nil && len(report.Missing) > 0 {
			err, blockReason = report.Failure(pl.Name), errPlacementCopyRefused
		}
		took := f.now().Sub(started)
		if err != nil {
			f.Logger.Warn("placement artifact copy failed", "placement", pl.Name, "revision", revision, "took", took.String(), "error", err)
			// A running copy is a normal wait; only a failed one is a placement block.
			blockCtx := context.WithoutCancel(copyCtx)
			pl.Allocator.notePlacementBlock(blockCtx, target.Organization, target.App, revision,
				fmt.Errorf("placement %s artifact copy: %w", pl.Name, blockReason))
			return
		}
		if err := pl.Allocator.clearPlacementBlock(copyCtx, revision); err != nil {
			f.Logger.Debug("clear placement block", "placement", pl.Name, "revision", revision, "error", err)
		}
		f.Logger.Info("placement artifact copy recorded", "placement", pl.Name, "revision", revision, "took", took.String())
	})
	return false, nil
}

// waitCopies waits for background copies; tests use it.
func (f *Fleet) waitCopies() { f.copies.Wait() }

// defaultCopyRetention keeps a retired revision's placement copies a day, so a quick rollback
// starts without copying again.
const defaultCopyRetention = 24 * time.Hour

// CleanPlacementCopies starts one background cleanup of retired revisions' copies on every
// placement whose store can delete; a cleanup still running is not started twice.
func (f *Fleet) CleanPlacementCopies(ctx context.Context) {
	retention := f.CopyRetention
	if retention <= 0 {
		retention = defaultCopyRetention
	}
	for _, pl := range f.placements {
		cleaner, ok := pl.Artifacts.(PlacementCleaner)
		if !ok {
			continue
		}
		key := "cleanup\x00" + pl.Name
		f.mu.Lock()
		if f.copying[key] {
			f.mu.Unlock()
			continue
		}
		f.copying[key] = true
		f.mu.Unlock()
		store := pl.Allocator.cfg.Store
		f.copies.Go(func() {
			defer func() {
				f.mu.Lock()
				delete(f.copying, key)
				f.mu.Unlock()
			}()
			call, cancel := context.WithTimeout(context.WithoutCancel(ctx), placementCopyTimeout)
			defer cancel()
			unlock := f.lockPlacementStore(pl.Name)
			defer unlock()
			removed, err := store.CleanPlacementCopies(call, pl.Name, cleaner, retention, 20)
			if err != nil {
				f.Logger.Warn("placement copy cleanup incomplete", "placement", pl.Name, "removed", removed, "error", err)
			} else if removed > 0 {
				f.Logger.Info("placement copies cleaned up", "placement", pl.Name, "removed", removed)
			}
		})
	}
}

// lockPlacementStore holds one placement's store for a copy or a cleanup.
func (f *Fleet) lockPlacementStore(placement string) func() {
	f.mu.Lock()
	m := f.stores[placement]
	if m == nil {
		m = &sync.Mutex{}
		f.stores[placement] = m
	}
	f.mu.Unlock()
	m.Lock()
	return m.Unlock
}
