package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// PlacementBlock says why the controller starts no worker for a revision (2026-11-18: a
// WebRTC app on workers without UDP ingress waited silently).
type PlacementBlock struct {
	Revision string    `json:"revision_id"`
	Reason   string    `json:"reason"`
	Since    time.Time `json:"since"`
	LastSeen time.Time `json:"last_seen"`
}

// placementBlocked reports whether err means the revision cannot be placed until something
// changes: no provider can serve it, or a pinned secret version is unavailable. A placement
// artifact copy still running is a normal startup wait, not a block; only a copy that failed is
// recorded (see Fleet.placementReady).
func placementBlocked(err error) bool {
	if errors.Is(err, errPlacementCopyPending) || errors.Is(err, errProviderSupplyPending) {
		return false
	}
	return errors.Is(err, ErrPlacementUnavailable) || errors.Is(err, ErrRevisionSecretsUnavailable)
}

// recordPlacementBlock stores the reason, keeping when it was first seen, and reports whether
// the block is new.
func (a *Allocator) recordPlacementBlock(ctx context.Context, org, app, revision, reason string) (bool, error) {
	var inserted bool
	err := a.cfg.Store.pool.QueryRow(ctx, `
INSERT INTO app_org_placement_blocks (revision_id, org_id, app, reason) VALUES ($1, $2, $3, $4)
ON CONFLICT (revision_id) DO UPDATE SET reason = EXCLUDED.reason, last_seen = now()
RETURNING xmax = 0`, revision, org, app, reason).Scan(&inserted)
	return inserted, err
}

// clearPlacementBlock removes the revision's block once a worker is allocated for it.
func (a *Allocator) clearPlacementBlock(ctx context.Context, revision string) error {
	_, err := a.cfg.Store.pool.Exec(ctx, `DELETE FROM app_org_placement_blocks WHERE revision_id = $1`, revision)
	return err
}

// readPlacementBlock returns the block on the app's active or desired revision, if any. A
// directory without migration 0053 has none.
func readPlacementBlock(ctx context.Context, tx pgx.Tx, org, app string) (*PlacementBlock, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('app_org_placement_blocks') IS NOT NULL`).Scan(&present); err != nil || !present {
		return nil, err
	}
	var b PlacementBlock
	err := tx.QueryRow(ctx, `
SELECT b.revision_id, b.reason, b.since, b.last_seen
FROM app_org_placement_blocks b
JOIN app_org_revision_state s ON s.org_id = b.org_id AND s.app = b.app
WHERE b.org_id = $1 AND b.app = $2 AND b.revision_id IN (s.active_revision_id, s.desired_revision_id)
ORDER BY b.last_seen DESC LIMIT 1`, org, app).Scan(&b.Revision, &b.Reason, &b.Since, &b.LastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &b, err
}
