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

var cacheHex = regexp.MustCompile(`^[a-f0-9]{64}$`)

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
	RegisterStartupCache(ctx context.Context, m Member, replica string, rec StartupCacheRecord) error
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

// RegisterStartupCache records a captured cache under its key in the replica's organization.
// The first registration of a key wins; a later one is a no-op. The API layer verifies the
// uploaded archive against rec before calling this.
func (s *Store) RegisterStartupCache(ctx context.Context, m Member, replica string, rec StartupCacheRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		owner, err := replicaOwner(ctx, tx, m, replica)
		if err != nil {
			return err
		}
		catalog, err := isCatalogOwner(ctx, tx, owner.Org)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_startup_caches (org_id,cache_key,archive_sha256,archive_bytes,content_bytes,files,manifest_sha256,catalog,app,revision_id,producer_replica)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (org_id,cache_key) DO NOTHING`,
			owner.Org, rec.Key, rec.ArchiveSHA256, rec.ArchiveBytes, rec.ContentBytes, rec.Files, rec.ManifestSHA256,
			catalog, owner.App, owner.Revision, replica)
		return err
	})
}

// isCatalogOwner reports whether org is the catalog owner; a directory without the catalog has
// none.
func isCatalogOwner(ctx context.Context, tx pgx.Tx, org string) (bool, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('catalog_settings') IS NOT NULL`).Scan(&present); err != nil || !present {
		return false, err
	}
	var owner bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_settings WHERE singleton AND owner_org=$1)`, org).Scan(&owner)
	return owner, err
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
