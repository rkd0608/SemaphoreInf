-- Organization app output is collected automatically with a fixed 30-day retention.
-- Preserve historical settings rows for rollback compatibility, but stop consulting them.
DROP TRIGGER IF EXISTS app_replica_logs_opt_in ON app_replica_logs;

CREATE OR REPLACE FUNCTION app_purge_app_output() RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
    purged integer;
    batches integer;
    gone_xid xid8;
BEGIN
    DELETE FROM app_replica_logs l USING app_replicas r
    WHERE l.replica_id = r.replica_id AND r.org_revision_id IS NOT NULL
      AND l.updated_at < now() - interval '30 days';
    GET DIAGNOSTICS purged = ROW_COUNT;
    WITH gone AS (
        DELETE FROM app_log_batches WHERE created_at < now() - interval '30 days' RETURNING xid
    )
    SELECT count(*), max(xid) INTO batches, gone_xid FROM gone;
    IF gone_xid IS NOT NULL THEN
        INSERT INTO app_stream_pruned (stream, pruned_xid) VALUES ('logs', gone_xid)
        ON CONFLICT (stream) DO UPDATE SET pruned_xid = GREATEST(app_stream_pruned.pruned_xid, EXCLUDED.pruned_xid);
    END IF;
    RETURN purged + batches;
END $$;

-- Project the platform's own fixed lifecycle codes into the existing log cursor.
-- Organization and revision come from the owning row, not from app output.
CREATE OR REPLACE FUNCTION app_log_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    subject text;
    revision text;
    label text;
    source text := TG_ARGV[0];
BEGIN
    IF source = 'worker' THEN
        subject := NEW.allocation_id;
        SELECT org_revision_id INTO revision FROM app_allocations WHERE allocation_id = subject;
        label := 'worker.' || NEW.name;
    ELSE
        subject := NEW.replica_id;
        SELECT org_revision_id INTO revision FROM app_replicas WHERE replica_id = subject;
        label := 'replica.' || NEW.kind || '.' || NEW.name;
    END IF;
    INSERT INTO app_log_batches (org_id, app, revision, replica_id, incarnation, seq, lines, line_count, created_at)
    SELECT v.org_id, v.app, v.revision_id, subject, 'platform:' || source, NEW.seq,
           jsonb_build_array(jsonb_build_object('t', NEW.at, 'stream', 'platform', 'text', label)), 1, NEW.at
    FROM app_org_revisions v WHERE v.revision_id = revision
    ON CONFLICT (replica_id, incarnation, seq) DO NOTHING;
    RETURN NULL;
END $$;

-- Some local fixtures exercise the log store without a fleet timeline.
DO $$
BEGIN
    IF to_regclass('app_replica_timeline') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS app_replica_lifecycle_log ON app_replica_timeline;
        CREATE TRIGGER app_replica_lifecycle_log AFTER INSERT ON app_replica_timeline
        FOR EACH ROW WHEN (NEW.kind IN ('state', 'phase', 'gateway_path', 'release'))
        EXECUTE FUNCTION app_log_lifecycle('replica');
        INSERT INTO app_log_batches (org_id, app, revision, replica_id, incarnation, seq, lines, line_count, created_at)
        SELECT v.org_id, v.app, v.revision_id, t.replica_id, 'platform:replica', t.seq,
               jsonb_build_array(jsonb_build_object('t', t.at, 'stream', 'platform', 'text', 'replica.' || t.kind || '.' || t.name)),
               1, t.at
        FROM app_replica_timeline t JOIN app_replicas r USING (replica_id)
        JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
        WHERE t.at >= now() - interval '1 hour' AND t.kind IN ('state', 'phase', 'gateway_path', 'release')
        ON CONFLICT (replica_id, incarnation, seq) DO NOTHING;
    END IF;
    IF to_regclass('app_allocation_timeline') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS app_worker_lifecycle_log ON app_allocation_timeline;
        CREATE TRIGGER app_worker_lifecycle_log AFTER INSERT ON app_allocation_timeline
        FOR EACH ROW EXECUTE FUNCTION app_log_lifecycle('worker');
        INSERT INTO app_log_batches (org_id, app, revision, replica_id, incarnation, seq, lines, line_count, created_at)
        SELECT v.org_id, v.app, v.revision_id, t.allocation_id, 'platform:worker', t.seq,
               jsonb_build_array(jsonb_build_object('t', t.at, 'stream', 'platform', 'text', 'worker.' || t.name)),
               1, t.at
        FROM app_allocation_timeline t JOIN app_allocations a USING (allocation_id)
        JOIN app_org_revisions v ON v.revision_id = a.org_revision_id
        WHERE t.at >= now() - interval '1 hour'
        ON CONFLICT (replica_id, incarnation, seq) DO NOTHING;
    END IF;
END $$;
