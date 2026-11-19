-- ADR-103 (P22-A6): app output captured line by line in numbered batches, followed live.
-- Opt-in and untrusted like every app output (ADR-067); kept for the app's output retention.
CREATE TABLE IF NOT EXISTS app_log_batches (
    batch_id     BIGSERIAL PRIMARY KEY,
    xid          xid8 NOT NULL DEFAULT pg_current_xact_id(),
    org_id       TEXT NOT NULL,
    app          TEXT NOT NULL,
    revision     TEXT NOT NULL DEFAULT '',
    replica_id   TEXT NOT NULL,
    incarnation  TEXT NOT NULL,
    seq          BIGINT NOT NULL CHECK (seq > 0),
    lines        JSONB NOT NULL DEFAULT '[]'::jsonb,
    line_count   INTEGER NOT NULL DEFAULT 0,
    bytes        INTEGER NOT NULL DEFAULT 0,
    dropped      INTEGER NOT NULL DEFAULT 0 CHECK (dropped >= 0),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (replica_id, incarnation, seq)
);
CREATE INDEX IF NOT EXISTS app_log_batches_stream ON app_log_batches (org_id, app, xid, batch_id);
CREATE INDEX IF NOT EXISTS app_log_batches_rate ON app_log_batches (replica_id, created_at);
CREATE INDEX IF NOT EXISTS app_log_batches_age ON app_log_batches (created_at);

-- Purge keeps the tail snapshots' rule (0039) and adds the batches, recording what it removed
-- so a follower behind it is told of the gap.
-- Only where the output setting exists (0039); elsewhere there is nothing to purge.
DO $$
BEGIN
IF to_regclass('app_org_app_output') IS NOT NULL THEN
EXECUTE $create$
CREATE OR REPLACE FUNCTION app_purge_app_output() RETURNS integer LANGUAGE plpgsql AS $fn$
DECLARE
    purged integer;
    batches integer;
    gone_xid xid8;
BEGIN
    DELETE FROM app_replica_logs l USING app_replicas r JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
        LEFT JOIN app_org_app_output o ON o.org_id = v.org_id AND o.app = v.app
    WHERE l.replica_id = r.replica_id
      AND (o.org_id IS NULL OR l.updated_at < now() - make_interval(hours => o.retention_hours));
    GET DIAGNOSTICS purged = ROW_COUNT;
    WITH gone AS (
        DELETE FROM app_log_batches b
        WHERE NOT EXISTS (
            SELECT 1 FROM app_org_app_output o
            WHERE o.org_id = b.org_id AND o.app = b.app
              AND b.created_at >= now() - make_interval(hours => o.retention_hours))
        RETURNING b.xid)
    SELECT count(*), max(xid) INTO batches, gone_xid FROM gone;
    IF gone_xid IS NOT NULL THEN
        INSERT INTO app_stream_pruned (stream, pruned_xid) VALUES ('logs', gone_xid)
        ON CONFLICT (stream) DO UPDATE SET pruned_xid = GREATEST(app_stream_pruned.pruned_xid, EXCLUDED.pruned_xid);
    END IF;
    RETURN purged + batches;
END $fn$
$create$;
END IF;
END $$;
