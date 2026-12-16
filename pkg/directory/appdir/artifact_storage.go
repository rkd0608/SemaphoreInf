package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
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
	owner, err := appartifact.BundleOrganization(key)
	return err == nil && owner == org && scope != "" && len(scope) <= 256 &&
		len(key) <= 1024 && path.Clean(key) == key && !strings.ContainsAny(key, "\\\x00") &&
		len(strings.TrimPrefix(key, "release-artifacts/"+org+"/")) > 0 && size >= 0 && size <= MaxArtifactStorageBytes
}
func reserveArtifactObject(ctx context.Context, tx pgx.Tx, org, scope, key string, size, limit, used int64, until time.Time) error {
	var deleting bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_artifact_storage_deletions WHERE org_id=$1 AND store_scope=$2 AND left($3,length(prefix))=prefix)`, org, scope, key).Scan(&deleting); err != nil {
		return err
	}
	if deleting {
		return ErrStateConflict
	}

	var existing int64
	var retired bool
	err := tx.QueryRow(ctx, `SELECT bytes,retired FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND object_key=$3`, org, scope, key).Scan(&existing, &retired)
	if err == nil {
		if retired || existing != size {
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
	if !validArtifactReservation(org, scope, key, size) || !validArtifactWriteDeadline(until) {
		return ErrStateConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := artifactStorageGate(ctx, tx, org, scope, key, false); err != nil {
		return err
	}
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
	if !validArtifactReservation(org, scope, key, size) || !validArtifactReservation(org, scope, canonical, size) || !validArtifactWriteDeadline(until) {
		return "", ErrStateConflict
	}
	// Only a checksum-bound attempt for this exact canonical chunk may be selected.
	expected := strings.Replace(canonical, "/chunks/", "/upload-attempts/", 1) + "/"
	checksum := strings.Split(strings.TrimPrefix(key, expected), "/")[0]
	suffix := strings.TrimPrefix(key, expected+checksum)
	if suffix != "" {
		nonce, err := hex.DecodeString(strings.TrimPrefix(suffix, "/"))
		if err != nil || len(nonce) != 16 || suffix != "/"+hex.EncodeToString(nonce) {
			return "", ErrStateConflict
		}
	}
	decoded, checksumErr := hex.DecodeString(checksum)
	if !strings.Contains(canonical, "/chunks/") || !strings.HasPrefix(key, expected) || checksumErr != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != checksum {
		return "", ErrStateConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err := artifactStorageGate(ctx, tx, org, scope, key, false); err != nil {
		return "", err
	}
	limit, used, err := artifactStorageLock(ctx, tx, org)
	if err != nil {
		return "", err
	}
	// Reuse only this checksum's current, non-retired attempt. A changed
	// checksum receives a distinct reservation; old attempts stay charged.
	var selected string
	var selectedSize int64
	err = tx.QueryRow(ctx, `SELECT u.object_key,o.bytes FROM app_artifact_storage_uploads u JOIN app_artifact_storage_objects o USING(org_id,store_scope,object_key) WHERE u.org_id=$1 AND u.store_scope=$2 AND u.canonical_key=$3 AND NOT o.retired`, org, scope, canonical).Scan(&selected, &selectedSize)
	if err == nil && strings.HasPrefix(selected, expected+checksum+"/") {
		if selectedSize != size {
			return "", ErrStateConflict
		}
		key = selected
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if err := reserveArtifactObject(ctx, tx, org, scope, key, size, limit, used, until); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE app_artifact_storage_objects SET external_write=true WHERE org_id=$1 AND store_scope=$2 AND object_key=$3`, org, scope, key); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app_artifact_storage_uploads(org_id,store_scope,canonical_key,object_key) VALUES($1,$2,$3,$4) ON CONFLICT(org_id,store_scope,canonical_key) DO UPDATE SET object_key=EXCLUDED.object_key`, org, scope, canonical, key)
	if err != nil {
		return "", err
	}
	return key, tx.Commit(ctx)
}
func (s *Store) ArtifactUploadKeys(ctx context.Context, scope, org, prefix string) (map[string]string, error) {
	if !validArtifactStoragePrefix(org, scope, prefix) {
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

// DeleteArtifactObjects records a durable prefix fence BEFORE any remote action.
// Failures leave the fence and charges in place. A retry takes a new operation ID;
// only that ID may finalize. Callbacks must touch only their captured physical
// keys, which are permanently tombstoned and never reused by later writes.
func (s *Store) DeleteArtifactObjects(ctx context.Context, scope, org, prefix string, remove func([]string) error) error {
	if !validArtifactDeletionPrefix(org, scope, prefix) || remove == nil {
		return ErrStateConflict
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	operation := hex.EncodeToString(nonce)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = artifactStorageGate(ctx, tx, org, scope, prefix+"complete.json", true); err != nil {
		return err
	}
	if _, _, err = artifactStorageLock(ctx, tx, org); err != nil {
		return err
	}
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND left(object_key,length($3))=$3 AND NOT retired AND write_until>clock_timestamp())`, org, scope, prefix).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrStateConflict
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app_artifact_storage_deletions(org_id,store_scope,prefix,operation_id) VALUES($1,$2,$3,$4) ON CONFLICT(org_id,store_scope,prefix) DO UPDATE SET operation_id=EXCLUDED.operation_id`, org, scope, prefix, operation); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT object_key FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND left(object_key,length($3))=$3`, org, scope, prefix)
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if err = remove(keys); err != nil {
		return err
	}
	// Remote I/O holds no transaction and does not weaken pgpool's five-second
	// idle guard. Conditional tombstones fence even a disconnected old writer.
	tx, err = s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, _, err = artifactStorageLock(ctx, tx, org); err != nil {
		return err
	}
	var current string
	if err = tx.QueryRow(ctx, `SELECT operation_id FROM app_artifact_storage_deletions WHERE org_id=$1 AND store_scope=$2 AND prefix=$3`, org, scope, prefix).Scan(&current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStateConflict
		}
		return err
	}
	if current != operation {
		return ErrStateConflict
	}
	var released int64
	if err = tx.QueryRow(ctx, `SELECT COALESCE(sum(bytes),0)::bigint FROM app_artifact_storage_objects WHERE org_id=$1 AND store_scope=$2 AND left(object_key,length($3))=$3`, org, scope, prefix).Scan(&released); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM app_artifact_storage_uploads WHERE org_id=$1 AND store_scope=$2 AND (left(canonical_key,length($3))=$3 OR left(object_key,length($3))=$3)`, org, scope, prefix); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM app_artifact_storage_keys WHERE org_id=$1 AND store_scope=$2 AND (left(canonical_key,length($3))=$3 OR left(object_key,length($3))=$3)`, org, scope, prefix); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE app_artifact_storage_objects SET bytes=0,retired=true WHERE org_id=$1 AND store_scope=$2 AND left(object_key,length($3))=$3`, org, scope, prefix); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE app_artifact_storage_accounts SET used_bytes=used_bytes-$2 WHERE org_id=$1`, org, released); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM app_artifact_storage_deletions WHERE org_id=$1 AND store_scope=$2 AND prefix=$3 AND operation_id=$4`, org, scope, prefix, operation); err != nil {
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

// Deletion and mapping scans accept exactly one bundle or blob, never an org-wide
// prefix or a partial digest which could match adjacent retained content.
func validArtifactStoragePrefix(org, scope, prefix string) bool {
	if !strings.HasSuffix(prefix, "/") || !validArtifactReservation(org, scope, prefix+"complete.json", 0) {
		return false
	}
	parts := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
	if len(parts) != 4 || (parts[2] != "_blobs" && !appspec.ValidName(parts[2])) {
		return false
	}
	digest, err := hex.DecodeString(parts[3])
	return err == nil && len(digest) == 32 && hex.EncodeToString(digest) == parts[3]
}

func validArtifactWriteDeadline(until time.Time) bool {
	// The object service may issue a five-minute grant. Leave clock/processing
	// headroom, but refuse unbounded or already-expired grants.
	now := time.Now()
	return until.After(now) && until.Before(now.Add(10*time.Minute))
}

// Short reservation transactions use one gate order: organization -> prefix ->
// account. Remote work uses durable inventory/deletion fences and holds no SQL
// transaction, preserving the pool idle guard and bounded parallel copying.
func artifactStorageGate(ctx context.Context, tx pgx.Tx, org, scope, key string, exclusive bool) error {
	parts := strings.Split(key, "/")
	if len(parts) < 5 {
		return ErrStateConflict
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "artifact-org/"+org); err != nil {
		return err
	}
	lock := "pg_advisory_xact_lock_shared"
	if exclusive {
		lock = "pg_advisory_xact_lock"
	}
	_, err := tx.Exec(ctx, `SELECT `+lock+`(hashtextextended($1,0))`, "artifact-prefix/"+scope+"/"+strings.Join(parts[:4], "/"))
	return err
}

// The reservation commits before remote I/O and survives ambiguous failures.
// Remote conditional writes use unique physical keys. Deletion installs permanent
// tombstones at every reserved key, so no live transaction is needed to fence a
// delayed request or one whose issuing process/connection has already failed.
func (s *Store) WriteArtifactObject(ctx context.Context, scope, org, key string, size int64, write func() error) error {
	if write == nil {
		return ErrStateConflict
	}
	if err := s.ReserveArtifactObject(ctx, scope, org, key, size, time.Now().Add(5*time.Minute)); err != nil {
		return err
	}
	return write()
}

func (s *Store) SelectArtifactObject(ctx context.Context, scope, org, canonical, candidate string, size int64) (string, error) {
	if !validArtifactReservation(org, scope, canonical, size) || !validArtifactReservation(org, scope, candidate, size) || !strings.HasPrefix(candidate, canonical+"/_writes/") {
		return "", ErrStateConflict
	}
	nonce, err := hex.DecodeString(strings.TrimPrefix(candidate, canonical+"/_writes/"))
	if err != nil || len(nonce) != 16 {
		return "", ErrStateConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err = artifactStorageGate(ctx, tx, org, scope, canonical, false); err != nil {
		return "", err
	}
	limit, used, err := artifactStorageLock(ctx, tx, org)
	if err != nil {
		return "", err
	}
	var key string
	err = tx.QueryRow(ctx, `SELECT object_key FROM app_artifact_storage_keys WHERE org_id=$1 AND store_scope=$2 AND canonical_key=$3`, org, scope, canonical).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		key = candidate
	} else if err != nil {
		return "", err
	}
	if err = reserveArtifactObject(ctx, tx, org, scope, key, size, limit, used, time.Now().Add(5*time.Minute)); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app_artifact_storage_keys(org_id,store_scope,canonical_key,object_key) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, org, scope, canonical, key); err != nil {
		return "", err
	}
	return key, tx.Commit(ctx)
}

func (s *Store) ArtifactObjectKey(ctx context.Context, scope, org, canonical string) (string, error) {
	if !validArtifactReservation(org, scope, canonical, 0) {
		return "", ErrStateConflict
	}
	var key string
	err := s.pool.QueryRow(ctx, `SELECT object_key FROM app_artifact_storage_keys WHERE org_id=$1 AND store_scope=$2 AND canonical_key=$3`, org, scope, canonical).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return canonical, nil
	}
	return key, err
}

func validArtifactDeletionPrefix(org, scope, prefix string) bool {
	if validArtifactStoragePrefix(org, scope, prefix) {
		return true
	}
	for _, suffix := range []string{"chunks/", "upload-attempts/"} {
		if strings.HasSuffix(prefix, suffix) && validArtifactStoragePrefix(org, scope, strings.TrimSuffix(prefix, suffix)) {
			return true
		}
	}
	return false
}

// ArtifactStorageRetainedBytes is an operator metric, never a customer cross-org API.
// Includes outstanding writes and uncertain retained versions; it is not bucket inventory.
func (s *Store) ArtifactStorageRetainedBytes(ctx context.Context) (string, error) {
	var total string
	err := s.pool.QueryRow(ctx, "SELECT COALESCE(sum(used_bytes),0)::text FROM app_artifact_storage_accounts").Scan(&total)
	return total, err
}
