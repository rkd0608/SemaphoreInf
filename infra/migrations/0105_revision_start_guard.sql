-- Crash-loop guard (ADR-144): a revision whose app failed start-up the same way several times,
-- and has never served, is marked failed. While the mark is open no worker starts a replica of
-- it, no machine is allocated for it and its workers are released. Fixed platform codes only;
-- the app's own output stays on its replica row. A cleared mark is kept so failures from before
-- the clear never count again.
CREATE TABLE IF NOT EXISTS app_revision_start_guards (
    revision_id TEXT PRIMARY KEY REFERENCES app_org_revisions(revision_id) ON DELETE CASCADE,
    org_id      TEXT NOT NULL,
    app         TEXT NOT NULL,
    phase       TEXT NOT NULL,
    reason      TEXT NOT NULL,
    failures    INT NOT NULL CHECK (failures > 0),
    window_s    INT NOT NULL CHECK (window_s > 0),
    replica_id  TEXT NOT NULL,
    failed_at   TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    cleared_at  TIMESTAMPTZ,
    clear_cause TEXT CHECK (clear_cause IN ('served','redeploy'))
);
CREATE INDEX IF NOT EXISTS app_revision_start_guards_open ON app_revision_start_guards (org_id, app)
WHERE cleared_at IS NULL;
