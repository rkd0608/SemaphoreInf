-- ADR-103: commit-ordered cursors for the live event stream.
ALTER TABLE app_events ADD COLUMN IF NOT EXISTS xid xid8 NOT NULL DEFAULT pg_current_xact_id();
CREATE INDEX IF NOT EXISTS app_events_stream ON app_events (tenant_id, xid, event_id);
-- The highest transaction whose rows pruning removed, per stream: a cursor at or below it may
-- have missed rows and is told so.
CREATE TABLE IF NOT EXISTS app_stream_pruned (
    stream       TEXT PRIMARY KEY,
    pruned_xid   xid8 NOT NULL
);
