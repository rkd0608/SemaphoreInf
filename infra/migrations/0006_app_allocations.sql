-- ADR-059: provider allocations with a durable ownership ledger. Intent is written before create.
ALTER TABLE app_members DROP CONSTRAINT IF EXISTS app_members_kind_check;
ALTER TABLE app_members ADD CONSTRAINT app_members_kind_check CHECK (kind IN ('agent','gateway','controller','host'));

CREATE TABLE IF NOT EXISTS app_allocations (
    allocation_id     TEXT PRIMARY KEY,
    cluster           TEXT NOT NULL,
    app               TEXT NOT NULL,
    spec_sha256       TEXT NOT NULL,
    provider_ref      TEXT,
    state             TEXT NOT NULL CHECK (state IN ('intent','running','unknown','terminating','terminated','failed','absent')),
    orphan            BOOLEAN NOT NULL DEFAULT false,
    controller_id     TEXT NOT NULL,
    controller_epoch  BIGINT NOT NULL,
    detail            TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS app_allocations_open_idx ON app_allocations (cluster, app, state);
