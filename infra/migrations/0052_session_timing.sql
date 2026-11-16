-- OPS-08: fixed-schema timing observations for settled, revision-bound sessions.
CREATE TABLE IF NOT EXISTS app_session_timing (
    session_id     TEXT PRIMARY KEY REFERENCES app_usage(session_id) ON DELETE CASCADE,
    org_id         TEXT NOT NULL,
    app            TEXT NOT NULL,
    revision_id    TEXT NOT NULL,
    ended_at       TIMESTAMPTZ NOT NULL,
    measurement    JSONB NOT NULL CHECK (jsonb_typeof(measurement)='object' AND octet_length(measurement::text) <= 2048),
    FOREIGN KEY (org_id, app, revision_id) REFERENCES app_org_revisions(org_id, app, revision_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS app_session_timing_retention ON app_session_timing (ended_at, session_id);
