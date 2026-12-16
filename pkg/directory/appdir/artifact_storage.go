//go:build wip_storage_quota

// Unfinished artifact storage quota work (Codex, 2026-12-15); excluded from builds until complete.

package appdir

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"strings"
	"time"
)

const DefaultArtifactStorageBytes int64 = 100 << 30
const MaxArtifactStorageBytes int64 = 1 << 50

func artifactStorageLock(ctx context.Context, tx pgx.Tx, org string) (int64, int64, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO app_artifact_storage_accounts(org_id) VALUES ($1) ON CONFLICT DO NOTHING`, org); err != nil {
		return 0, 0, err
	}
	var limit, used int64
	var ready bool
	err := tx.QueryRow(ctx, `SELECT max_bytes,used_bytes,inventory_ready FROM app_artifact_storage_accounts WHERE org_id=$1 FOR UPDATE`, org).Scan(&limit, &used, &ready)
	if err == nil && !ready {
		err = appartifact.ErrStorageInventory
	}
	return limit, used, err
}
func validArtifactReservation(org, scope, key string, size int64) bool {
	return org != "" && scope != "" && len(scope) <= 256 && strings.HasPrefix(key, "release-artifacts/"+org+"/") && len(key) <= 1024 && size >= 0 && size <= MaxArtifactStorageBytes
}
func reserveArtifactObject(ctx context.Context, tx pgx.Tx, org, scope, key string, size, limit, used int64, until time.Time) error {
	var existing int64
	err := tx.QueryRow(ctx, `SELECT bytes FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND object_key=$3`, org, scope, key).Scan(&existing)
	if err == nil {
		if existing != size {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app_artifact_storage_objects SET write_until=GREATEST(write_until,$4) WHERE org_id=$1 AND store_scope=$2 AND object_key=$3`, org, scope, key, until)
		return err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if size > limit-used {
		return appartifact.ErrStorageQuota
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app_artifact_storage_objects(org_id,store_scope,object_key,bytes,write_until) VALUES ($1,$2,$3,$4,$5)`, org, scope, key, size, until); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE app_artifact_storage_accounts SET used_bytes=used_bytes+$2 WHERE org_id=$1`, org, size)
	return err
}
func (s *Store) ReserveArtifactObject(ctx context.Context, scope, org, key string, size int64, until time.Time) error {
	if !validArtifactReservation(org, scope, key, size) {
		return ErrStateConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	limit, used, err := artifactStorageLock(ctx, tx, org)
	if err != nil {
		return err
	}
	if err := reserveArtifactObject(ctx, tx, org, scope, key, size, limit, used, until); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s *Store) SelectArtifactUpload(ctx context.Context, scope, org, canonical, key string, size int64, until time.Time) (string, error) {
	if !validArtifactReservation(org, scope, key, size) || !strings.HasPrefix(canonical, "release-artifacts/"+org+"/") || len(canonical) > 1024 {
		return "", ErrStateConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	limit, used, err := artifactStorageLock(ctx, tx, org)
	if err != nil {
		return "", err
	}
	if err := reserveArtifactObject(ctx, tx, org, scope, key, size, limit, used, until); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app_artifact_storage_uploads(org_id,store_scope,canonical_key,object_key) VALUES($1,$2,$3,$4) ON CONFLICT(org_id,store_scope,canonical_key) DO UPDATE SET object_key=EXCLUDED.object_key`, org, scope, canonical, key)
	if err != nil {
		return "", err
	}
	return key, tx.Commit(ctx)
}
func (s *Store) ArtifactUploadKeys(ctx context.Context, scope, org, prefix string) (map[string]string, error) {
	if !strings.HasPrefix(prefix, "release-artifacts/"+org+"/") {
		return nil, ErrStateConflict
	}
	rows, err := s.pool.Query(ctx, `SELECT canonical_key,object_key FROM app_artifact_storage_uploads WHERE org_id=$1 AND store_scope=$2 AND left(canonical_key,length($3))=$3 LIMIT 2305`, org, scope, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var canonical, key string
		if err := rows.Scan(&canonical, &key); err != nil {
			return nil, err
		}
		out[canonical] = key
	}
	if len(out) > 2304 {
		return nil, ErrStateConflict
	}
	return out, rows.Err()
}

// DeleteArtifactObjects keeps quota reserved while deletion is uncertain and
// excludes new write grants while every version in the prefix is being removed.
func (s *Store) DeleteArtifactObjects(ctx context.Context, scope, org, prefix string, remove func() error) error {
	if !strings.HasPrefix(prefix, "release-artifacts/"+org+"/") || remove == nil {
		return ErrStateConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, _, err := artifactStorageLock(ctx, tx, org); err != nil {
		return err
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND left(object_key,length($3))=$3 AND write_until>clock_timestamp())`, org, scope, prefix).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrStateConflict
	}
	if err := remove(); err != nil {
		return err
	}
	var released int64
	if err := tx.QueryRow(ctx, `WITH gone AS (DELETE FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND left(object_key,length($3))=$3 RETURNING bytes) SELECT COALESCE(sum(bytes),0)::bigint FROM gone`, org, scope, prefix).Scan(&released); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_artifact_storage_accounts SET used_bytes=used_bytes-$2 WHERE org_id=$1`, org, released); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetArtifactStorageLimit is operator-only at the API boundary; zero restores the default.
func (s *Store) SetArtifactStorageLimit(ctx context.Context, org string, limit int64) error {
	if limit == 0 {
		limit = DefaultArtifactStorageBytes
	}
	if limit < 1 || limit > MaxArtifactStorageBytes {
		return ErrOrgConflict
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO app_artifact_storage_accounts(org_id,max_bytes) VALUES($1,$2) ON CONFLICT(org_id) DO UPDATE SET max_bytes=EXCLUDED.max_bytes`, org, limit)
	return err
}
