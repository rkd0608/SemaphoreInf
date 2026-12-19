-- ADR-153 startup caches: compile and JIT caches captured after a revision's first ready start
-- on a GPU SKU, keyed by sha256(format, image digest, revision config, weights, GPU name,
-- compute capability, SM count, GPU count, driver). A cache is code, so it belongs to the
-- organization that produced it; the only rows another organization may read are the catalog
-- owner's (catalog = true, set at registration from catalog_settings.owner_org).
CREATE TABLE IF NOT EXISTS app_startup_caches (
    org_id           TEXT NOT NULL,
    cache_key        TEXT NOT NULL CHECK (cache_key ~ '^[a-f0-9]{64}$'),
    archive_sha256   TEXT NOT NULL CHECK (archive_sha256 ~ '^[a-f0-9]{64}$'),
    archive_bytes    BIGINT NOT NULL CHECK (archive_bytes > 0),
    content_bytes    BIGINT NOT NULL CHECK (content_bytes >= 0),
    files            INTEGER NOT NULL CHECK (files >= 0),
    manifest_sha256  TEXT NOT NULL CHECK (manifest_sha256 ~ '^[a-f0-9]{64}$'),
    catalog          BOOLEAN NOT NULL DEFAULT false,
    app              TEXT NOT NULL,
    revision_id      TEXT NOT NULL,
    producer_replica TEXT NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (org_id, cache_key)
);
CREATE INDEX IF NOT EXISTS app_startup_caches_catalog ON app_startup_caches (cache_key) WHERE catalog;

-- A replica's startup cache outcome (hit, miss, captured) joins its start timeline.
DO $$
BEGIN
    IF to_regclass('app_replica_timeline') IS NOT NULL THEN
        ALTER TABLE app_replica_timeline DROP CONSTRAINT IF EXISTS app_replica_timeline_kind_check;
        ALTER TABLE app_replica_timeline ADD CONSTRAINT app_replica_timeline_kind_check
            CHECK (kind IN ('state','phase','gateway_path','session','release','startup_cache'));
    END IF;
END $$;
