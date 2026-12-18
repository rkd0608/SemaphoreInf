-- Plan 39 R5b: dedicated copies of catalog revisions (POST /v1/orgs/{org}/apps:from-catalog).
-- One row per app incarnation made from a catalog revision: where it came from, the licence
-- class it was copied under, and the conditions that travel with the copy (ADR-152 §5).
-- Append-only. Re-run on every boot, so every statement is idempotent.

CREATE TABLE IF NOT EXISTS app_catalog_copies (
    org_id             TEXT NOT NULL,
    app                TEXT NOT NULL,
    app_id             TEXT NOT NULL,
    model_id           TEXT NOT NULL,
    revision_id        DATE NOT NULL,
    release_id         TEXT NOT NULL,
    licence_class      TEXT NOT NULL
        CHECK (licence_class IN ('commercial', 'commercial_conditions', 'needs_agreement')),
    -- The approved family template for commercial_conditions; NULL otherwise.
    conditions         JSONB,
    replicas           INTEGER NOT NULL CHECK (replicas BETWEEN 1 AND 8),
    source_app         TEXT NOT NULL,
    source_revision_id TEXT NOT NULL,
    org_revision_id    TEXT NOT NULL,
    created_by         TEXT NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (org_id, app_id),
    CONSTRAINT app_catalog_copies_conditions
        CHECK ((licence_class = 'commercial_conditions') = (conditions IS NOT NULL)),
    CONSTRAINT app_catalog_copies_revision
        FOREIGN KEY (model_id, revision_id) REFERENCES catalog_revisions (model_id, revision_id),
    CONSTRAINT app_catalog_copies_incarnation
        FOREIGN KEY (app_id) REFERENCES app_incarnations (app_id)
);

CREATE INDEX IF NOT EXISTS app_catalog_copies_by_revision ON app_catalog_copies (model_id, revision_id);

CREATE OR REPLACE FUNCTION app_catalog_copies_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'app_catalog_copies is append-only';
END;
$$;

DROP TRIGGER IF EXISTS app_catalog_copies_append_only ON app_catalog_copies;
CREATE TRIGGER app_catalog_copies_append_only
    BEFORE UPDATE OR DELETE ON app_catalog_copies
    FOR EACH ROW EXECUTE FUNCTION app_catalog_copies_append_only();

DROP TRIGGER IF EXISTS app_catalog_copies_no_truncate ON app_catalog_copies;
CREATE TRIGGER app_catalog_copies_no_truncate
    BEFORE TRUNCATE ON app_catalog_copies
    FOR EACH STATEMENT EXECUTE FUNCTION app_catalog_copies_append_only();
