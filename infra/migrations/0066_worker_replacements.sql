-- P22-C1 (ADR-110): operator drain and replace. A drain is the existing compact ledger mark
-- (`release_requested_at`); a replace is a pending row that adds one to desired capacity until an
-- extra admittable worker exists, then drains the old one. One pending replacement per worker.
CREATE TABLE IF NOT EXISTS app_worker_replacements (
    replacement_id TEXT PRIMARY KEY,
    org_id         TEXT NOT NULL REFERENCES app_organizations(org_id) ON DELETE CASCADE,
    app            TEXT NOT NULL,
    revision_id    TEXT NOT NULL,
    worker_id      TEXT NOT NULL REFERENCES app_allocations(allocation_id) ON DELETE CASCADE,
    requested_by   TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','done','cancelled')),
    requested_at   TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    done_at        TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS app_worker_replacements_pending
    ON app_worker_replacements (worker_id) WHERE state='pending';
CREATE INDEX IF NOT EXISTS app_worker_replacements_scope
    ON app_worker_replacements (org_id, app, revision_id) WHERE state='pending';
