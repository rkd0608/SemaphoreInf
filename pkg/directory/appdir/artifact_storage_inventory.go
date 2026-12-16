package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appartifact"
)

type ArtifactStorageUsage struct {
	LimitBytes     int64 `json:"limit_bytes"`
	ReservedBytes  int64 `json:"reserved_bytes"`
	InventoryReady bool  `json:"inventory_ready"`
}

func (s *Store) ArtifactStorageUsage(ctx context.Context, org string) (ArtifactStorageUsage, error) {
	out := ArtifactStorageUsage{LimitBytes: DefaultArtifactStorageBytes, InventoryReady: true}
	err := s.pool.QueryRow(ctx, `SELECT max_bytes,used_bytes,inventory_ready FROM app_artifact_storage_accounts WHERE org_id=$1`, org).Scan(&out.LimitBytes, &out.ReservedBytes, &out.InventoryReady)
	if errors.Is(err, pgx.ErrNoRows) {
		err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_organizations WHERE org_id=$1)`, org).Scan(&out.InventoryReady)
		if err == nil && !out.InventoryReady {
			err = ErrOrgConflict
		}
	}
	return out, err
}

// ReconcileArtifactStorage is operator-only. The caller confirms ALL pre-quota
// writers and grants revoked AND drained, all historical stores included, and
// permanent tombstones protected against lifecycle/external deletion.
// A durable epoch fences current writers before any remote scan. Failures leave
// inventory_ready=false. Only this epoch may publish the complete inventory.
// Missing objects never refund existing reservations; a delayed write can still
// finish. Only fenced deletion may reclaim those payload reservations.
func (s *Store) ReconcileArtifactStorage(ctx context.Context, org string, stores map[string]func() (map[string]int64, error), legacyWritersFenced bool) error {
	if !legacyWritersFenced || len(stores) == 0 {
		return appartifact.ErrStorageInventory
	}
	var epoch int64
	err := s.pool.QueryRow(ctx, `INSERT INTO app_artifact_storage_accounts(org_id,inventory_ready,inventory_epoch) VALUES($1,false,1) ON CONFLICT(org_id) DO UPDATE SET inventory_ready=false,inventory_epoch=app_artifact_storage_accounts.inventory_epoch+1 RETURNING inventory_epoch`, org).Scan(&epoch)
	if err != nil {
		return err
	}
	// The account update serialized against reservations. No current reservation
	// may grow while this inventory is fenced; already admitted writes stay charged.
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT store_scope FROM app_artifact_storage_objects WHERE org_id=$1`, org)
	if err != nil {
		return err
	}
	var scopes []string
	for rows.Next() {
		var scope string
		if err = rows.Scan(&scope); err != nil {
			rows.Close()
			return err
		}
		scopes = append(scopes, scope)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		if stores[scope] == nil {
			return appartifact.ErrStorageInventory
		}
	}
	snapshots := map[string]map[string]int64{}
	count := 0
	for scope, scan := range stores {
		if scope == "" || len(scope) > 256 || scan == nil {
			return ErrStateConflict
		}
		snapshot, err := scan()
		if err != nil {
			return err
		}
		count += len(snapshot)
		if count > 100000 {
			return ErrStateConflict
		}
		for key, size := range snapshot {
			if !validArtifactReservation(org, scope, key, size) {
				return ErrStateConflict
			}
		}
		snapshots[scope] = snapshot
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var current int64
	if err = tx.QueryRow(ctx, `SELECT inventory_epoch FROM app_artifact_storage_accounts WHERE org_id=$1 FOR UPDATE`, org).Scan(&current); err != nil {
		return err
	}
	if current != epoch {
		return ErrStateConflict
	}
	for scope, snapshot := range snapshots {
		for key, size := range snapshot {
			var retired bool
			err = tx.QueryRow(ctx, `SELECT retired FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND object_key=$3`, org, scope, key).Scan(&retired)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if retired && size != 0 {
				return appartifact.ErrStorageInventory
			}
			if _, err = tx.Exec(ctx, `INSERT INTO app_artifact_storage_objects(org_id,store_scope,object_key,bytes,write_until) VALUES($1,$2,$3,$4,$5) ON CONFLICT(org_id,store_scope,object_key) DO UPDATE SET bytes=GREATEST(app_artifact_storage_objects.bytes,EXCLUDED.bytes)`, org, scope, key, size, time.Now()); err != nil {
				return err
			}
		}
	}
	var total int64
	// SUM(bigint) uses numeric; out-of-range int64 totals refuse without overflow.
	if err = tx.QueryRow(ctx, `SELECT COALESCE(sum(bytes),0) FROM app_artifact_storage_objects WHERE org_id=$1`, org).Scan(&total); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE app_artifact_storage_accounts SET used_bytes=$2,inventory_ready=true WHERE org_id=$1 AND inventory_epoch=$3`, org, total, epoch); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
