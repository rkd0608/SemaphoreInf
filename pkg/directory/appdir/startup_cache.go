package appdir

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

// Startup cache registry (ADR-153, migration 0128). A worker looks up the cache for its key,
// registers the cache its replica captured, and records the replica's cache outcome on the
// start timeline. Every call is fenced by the agent's live epoch and the replica it owns, and
// the organization always comes from that replica's revision, never from the worker. A cache
// is read only by the organization that produced it, or from the catalog owner's caches.

// Startup cache outcomes on the timeline.
const (
	timelineStartupCache     = "startup_cache"
	StartupCacheOutcomeHit   = "hit"
	StartupCacheOutcomeMiss  = "miss"
	StartupCacheOutcomeTaken = "captured"
	maxStartupCacheFiles     = 500_000
	maxStartupCacheBytes     = int64(64 << 30)
)

var (
	cacheHex   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	cacheOrgID = regexp.MustCompile(`^org_[a-f0-9]{64}$`)
)

// StartupCacheRecord is one registered cache.
type StartupCacheRecord struct {
	Key            string `json:"key"`
	ArchiveSHA256  string `json:"archive_sha256"`
	ArchiveBytes   int64  `json:"archive_bytes"`
	ContentBytes   int64  `json:"content_bytes"`
	Files          int    `json:"files"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Catalog        bool   `json:"catalog,omitempty"`
}

// Validate checks a record a worker sends; the content bound is the spec's maximum.
func (r StartupCacheRecord) Validate() error {
	if !cacheHex.MatchString(r.Key) || !cacheHex.MatchString(r.ArchiveSHA256) || !cacheHex.MatchString(r.ManifestSHA256) ||
		r.ArchiveBytes <= 0 || r.ContentBytes < 0 || r.ContentBytes > maxStartupCacheBytes ||
		r.Files < 0 || r.Files > maxStartupCacheFiles {
		return fmt.Errorf("%w: startup cache record", ErrInvalid)
	}
	return nil
}

// StartupCacheDirectory is the worker's registry of startup caches.
type StartupCacheDirectory interface {
	LookupStartupCache(ctx context.Context, m Member, replica, key string) (StartupCacheRecord, bool, error)
	// StartupCacheTaken reports whether the replica's organization already has a cache for key
	// that a capture replacing the archive replaces ("" for none) may not overwrite.
	StartupCacheTaken(ctx context.Context, m Member, replica, key, replaces string) (bool, error)
	RegisterStartupCache(ctx context.Context, m Member, replica string, rec StartupCacheRecord, replaces string) (bool, error)
	RecordStartupCacheOutcome(ctx context.Context, m Member, replica, outcome string) error
}

// ownedReplica is any state of a replica this agent incarnation owns.
const ownedReplica = `p.replica_id=$1 AND p.agent_id=$2 AND p.agent_epoch=$3 AND p.org_revision_id IS NOT NULL`

// StartupCacheOwner is the organization, app and revision of a replica an agent owns.
type StartupCacheOwner struct {
	Org, App, Revision string
}

func replicaOwner(ctx context.Context, tx pgx.Tx, m Member, replica string) (StartupCacheOwner, error) {
	var o StartupCacheOwner
	err := tx.QueryRow(ctx, `
SELECT v.org_id,v.app,v.revision_id FROM app_replicas p
JOIN app_org_revisions v ON v.revision_id=p.org_revision_id AND v.app=p.app
WHERE `+ownedReplica, replica, m.ID, m.Epoch).Scan(&o.Org, &o.App, &o.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrStateConflict
	}
	return o, err
}

// StartupCacheOwner returns the owner of a replica the agent holds, for the API layer that
// signs object grants in that organization.
func (s *Store) StartupCacheOwner(ctx context.Context, m Member, replica string) (StartupCacheOwner, error) {
	var o StartupCacheOwner
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		var err error
		o, err = replicaOwner(ctx, tx, m, replica)
		return err
	})
	return o, err
}

// LookupStartupCache returns the cache for key in the replica's organization, else the catalog
// owner's cache for the same key. The key covers the exact image digest, configuration,
// weights and GPU SKU, so a catalog cache is only ever found for the same catalog image.
func (s *Store) LookupStartupCache(ctx context.Context, m Member, replica, key string) (StartupCacheRecord, bool, error) {
	if !cacheHex.MatchString(key) {
		return StartupCacheRecord{}, false, fmt.Errorf("%w: startup cache key", ErrInvalid)
	}
	var rec StartupCacheRecord
	found := false
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		owner, err := replicaOwner(ctx, tx, m, replica)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
SELECT cache_key,archive_sha256,archive_bytes,content_bytes,files,manifest_sha256,catalog
FROM app_startup_caches WHERE cache_key=$1 AND (org_id=$2 OR catalog)
ORDER BY (org_id=$2) DESC, created_at LIMIT 1`, key, owner.Org).
			Scan(&rec.Key, &rec.ArchiveSHA256, &rec.ArchiveBytes, &rec.ContentBytes, &rec.Files, &rec.ManifestSHA256, &rec.Catalog)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	return rec, found, err
}

// StartupCacheSource says where a found record's archive is stored: in the replica's own
// organization, or the catalog owner's.
func (s *Store) StartupCacheSource(ctx context.Context, m Member, replica string, rec StartupCacheRecord) (StartupCacheOwner, error) {
	var o StartupCacheOwner
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		owner, err := replicaOwner(ctx, tx, m, replica)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
SELECT org_id,app,revision_id FROM app_startup_caches
WHERE cache_key=$1 AND archive_sha256=$2 AND (org_id=$3 OR catalog)
ORDER BY (org_id=$3) DESC, created_at LIMIT 1`, rec.Key, rec.ArchiveSHA256, owner.Org).Scan(&o.Org, &o.App, &o.Revision)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

// StartupCacheTaken reports whether the replica's organization has a cache for key that a
// capture may not overwrite: any registered cache when replaces is "", else one whose archive
// is not replaces. A worker asks before uploading, so a second miss of the same key does not
// upload an archive nobody will read.
func (s *Store) StartupCacheTaken(ctx context.Context, m Member, replica, key, replaces string) (bool, error) {
	if !cacheHex.MatchString(key) || (replaces != "" && !cacheHex.MatchString(replaces)) {
		return false, fmt.Errorf("%w: startup cache key", ErrInvalid)
	}
	var taken bool
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		owner, err := replicaOwner(ctx, tx, m, replica)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM app_startup_caches WHERE org_id=$1 AND cache_key=$2 AND ($3='' OR archive_sha256<>$3))`,
			owner.Org, key, replaces).Scan(&taken)
	})
	return taken, err
}

// RegisterStartupCache records a captured cache under its key in the replica's organization and
// reports whether it did. The first registration of a key wins and a later one is a no-op,
// except that a capture naming replaces takes the place of exactly that archive: a cache that
// failed to restore. The API layer verifies the uploaded archive against rec before calling
// this.
func (s *Store) RegisterStartupCache(ctx context.Context, m Member, replica string, rec StartupCacheRecord, replaces string) (bool, error) {
	if err := rec.Validate(); err != nil {
		return false, err
	}
	if replaces != "" && (!cacheHex.MatchString(replaces) || replaces == rec.ArchiveSHA256) {
		return false, fmt.Errorf("%w: startup cache replacement", ErrInvalid)
	}
	registered := false
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		owner, err := replicaOwner(ctx, tx, m, replica)
		if err != nil {
			return err
		}
		catalog, err := isCatalogRevision(ctx, tx, owner)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO app_startup_caches (org_id,cache_key,archive_sha256,archive_bytes,content_bytes,files,manifest_sha256,catalog,app,revision_id,producer_replica)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (org_id,cache_key) DO UPDATE SET
  archive_sha256=EXCLUDED.archive_sha256, archive_bytes=EXCLUDED.archive_bytes, content_bytes=EXCLUDED.content_bytes,
  files=EXCLUDED.files, manifest_sha256=EXCLUDED.manifest_sha256, catalog=EXCLUDED.catalog, app=EXCLUDED.app,
  revision_id=EXCLUDED.revision_id, producer_replica=EXCLUDED.producer_replica, created_at=clock_timestamp()
WHERE $12<>'' AND app_startup_caches.archive_sha256=$12`,
			owner.Org, rec.Key, rec.ArchiveSHA256, rec.ArchiveBytes, rec.ContentBytes, rec.Files, rec.ManifestSHA256,
			catalog, owner.App, owner.Revision, replica, replaces)
		registered = err == nil && tag.RowsAffected() == 1
		return err
	})
	return registered, err
}

// isCatalogRevision reports whether the replica runs a catalog revision: its app is a catalog
// revision's app and its organization is the catalog owner. Only such caches are readable by
// other organizations, so a catalog owner's ordinary apps never publish theirs. A directory
// without the catalog has none.
func isCatalogRevision(ctx context.Context, tx pgx.Tx, owner StartupCacheOwner) (bool, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('catalog_settings') IS NOT NULL AND to_regclass('catalog_revisions') IS NOT NULL`).
		Scan(&present); err != nil || !present {
		return false, err
	}
	var catalog bool
	err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM catalog_settings s JOIN catalog_revisions r ON r.app=$2 WHERE s.singleton AND s.owner_org=$1)`,
		owner.Org, owner.App).Scan(&catalog)
	return catalog, err
}

// PurgeStartupCaches is the operator's removal of registered caches: the cache under key in org,
// or every cache of org when key is "". Later starts of those keys miss and capture afresh. It
// removes registry rows only; the archives stay in the organization's object store.
func (s *Store) PurgeStartupCaches(ctx context.Context, org, key string) (int64, error) {
	if !cacheOrgID.MatchString(org) || (key != "" && !cacheHex.MatchString(key)) {
		return 0, fmt.Errorf("%w: startup cache purge needs an organization ID and an optional cache key", ErrInvalid)
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM app_startup_caches WHERE org_id=$1 AND ($2='' OR cache_key=$2)`, org, key)
	if err != nil {
		return 0, fmt.Errorf("appdir: purge startup caches: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RecordStartupCacheOutcome appends hit, miss or captured to the replica's timeline.
func (s *Store) RecordStartupCacheOutcome(ctx context.Context, m Member, replica, outcome string) error {
	switch outcome {
	case StartupCacheOutcomeHit, StartupCacheOutcomeMiss, StartupCacheOutcomeTaken:
	default:
		return fmt.Errorf("%w: startup cache outcome", ErrInvalid)
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name)
SELECT p.replica_id,p.agent_epoch,p.generation,'startup_cache',$4 FROM app_replicas p WHERE `+ownedReplica,
			replica, m.ID, m.Epoch, outcome)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}
