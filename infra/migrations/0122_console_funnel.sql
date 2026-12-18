-- Plan 39 R5b: the console's seven funnel events (Plan 39 §9a). Each accepted event is written
-- to app_events (kind funnel.<event>), which the telemetry shipper copies to ClickHouse
-- (ADR-101). This table dedupes the ingestion: one row per user, event and model per UTC day,
-- or per user, event and model ever for the first_* events (day 1970-01-01); the store also caps
-- one user's new rows per day (appdir.MaxFunnelMarksPerUserDay). Only a hash of the user's
-- subject is kept. Re-run on every boot.
CREATE TABLE IF NOT EXISTS app_funnel_marks (
    org_id     TEXT NOT NULL,
    user_hash  TEXT NOT NULL CHECK (user_hash ~ '^[0-9a-f]{32}$'),
    event      TEXT NOT NULL CHECK (event IN ('model_page_view', 'first_playground_session', 'get_code_copy',
                   'key_created', 'first_api_session', 'first_top_up', 'dedicated_deployed')),
    model      TEXT NOT NULL DEFAULT '' CHECK (length(model) <= 160),
    day        DATE NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (org_id, user_hash, event, model, day)
);
CREATE INDEX IF NOT EXISTS app_funnel_marks_created ON app_funnel_marks (created_at);
