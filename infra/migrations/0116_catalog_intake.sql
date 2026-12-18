-- Plan 39 R6 (ADR-152 §4.1): what the Hugging Face watcher saw of each release, beyond the
-- release record's own columns; popularity readings over time; and the watcher's resumable
-- cursors. Written only through the operator API (`sema-app catalog-intake`, off by default).

-- One row per release: the intake metadata the release record has no column for.
CREATE TABLE IF NOT EXISTS catalog_release_intake (
    release_id       TEXT PRIMARY KEY REFERENCES catalog_releases(release_id),
    pipeline_tag     TEXT NOT NULL DEFAULT '' CHECK (length(pipeline_tag) <= 100),
    library          TEXT NOT NULL DEFAULT '' CHECK (length(library) <= 100),
    base_models      TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(base_models) <= 10),
    licence_tag      TEXT NOT NULL DEFAULT '' CHECK (length(licence_tag) <= 100),
    licence_name     TEXT NOT NULL DEFAULT '' CHECK (length(licence_name) <= 200),
    licence_link     TEXT NOT NULL DEFAULT '' CHECK (length(licence_link) <= 500),
    gated_mode       TEXT NOT NULL DEFAULT '' CHECK (gated_mode IN ('','auto','manual')),
    has_licence_file BOOLEAN NOT NULL,
    licence_files    TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(licence_files) <= 20),
    -- SHA-256 over the weight files' paths and LFS ids: a later commit with the same digest
    -- changed only the card or config, and is recorded here rather than as a new release.
    weights_digest   TEXT NOT NULL CHECK (weights_digest ~ '^[0-9a-f]{64}$'),
    weight_files     INTEGER NOT NULL CHECK (weight_files >= 0),
    card_sha256      TEXT NOT NULL DEFAULT '' CHECK (card_sha256 = '' OR card_sha256 ~ '^[0-9a-f]{64}$'),
    -- The newest commit seen with these weights (may be later than the release's revision).
    latest_revision  TEXT NOT NULL CHECK (latest_revision ~ '^[0-9a-f]{40}$'),
    last_modified    TIMESTAMPTZ,
    first_seen_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_seen_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    observed_by      TEXT NOT NULL CHECK (observed_by <> '' AND length(observed_by) <= 100)
);

-- The watcher finds the newest release of a repo with the same weights (then probes the
-- intake row by its key).
CREATE INDEX IF NOT EXISTS catalog_releases_repo_idx ON catalog_releases (source, repo, intake_at DESC);

-- Popularity readings, append-only, at most one an hour per release (the store skips the
-- rest); the release record keeps the latest.
CREATE TABLE IF NOT EXISTS catalog_release_popularity (
    release_id    TEXT NOT NULL REFERENCES catalog_releases(release_id),
    observed_at   TIMESTAMPTZ NOT NULL,
    likes         BIGINT NOT NULL CHECK (likes >= 0),
    downloads_30d BIGINT NOT NULL CHECK (downloads_30d >= 0),
    PRIMARY KEY (release_id, observed_at)
);

-- Append-only intake history is never truncated either.
CREATE OR REPLACE FUNCTION catalog_intake_no_truncate() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = 'check_violation';
END $$;

-- catalog_append_only() is 0110's; triggers are created once, as there.
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_release_popularity_append_only'
                   AND tgrelid = 'catalog_release_popularity'::regclass) THEN
        CREATE TRIGGER catalog_release_popularity_append_only BEFORE UPDATE OR DELETE ON catalog_release_popularity
            FOR EACH ROW EXECUTE FUNCTION catalog_append_only();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_release_popularity_no_truncate'
                   AND tgrelid = 'catalog_release_popularity'::regclass) THEN
        CREATE TRIGGER catalog_release_popularity_no_truncate BEFORE TRUNCATE ON catalog_release_popularity
            FOR EACH STATEMENT EXECUTE FUNCTION catalog_intake_no_truncate();
    END IF;
END $$;

-- A watcher's high-water mark per filter (a pipeline tag or a followed org): the newest
-- lastModified it has fully processed. A run interrupted before the end leaves it unchanged,
-- and the next run repeats the gap idempotently.
CREATE TABLE IF NOT EXISTS catalog_intake_cursors (
    watcher    TEXT NOT NULL CHECK (watcher ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    filter_key TEXT NOT NULL CHECK (filter_key ~ '^(pipeline|author):[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$'),
    high_water TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (watcher, filter_key)
);
