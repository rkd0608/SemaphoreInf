-- OPS-03 (ADR-067): an organization app's output is untrusted and opt-in. No row here means
-- no output is stored. A row keeps output for retention_hours. Legacy tenant apps (no
-- organization revision) are unchanged.
CREATE TABLE IF NOT EXISTS app_org_app_output (
    org_id          TEXT NOT NULL REFERENCES app_organizations(org_id),
    app             TEXT NOT NULL,
    retention_hours INTEGER NOT NULL CHECK (retention_hours BETWEEN 1 AND 720),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, app)
);

-- Every writer is covered: output of an organization replica whose app has not opted in is
-- silently not stored. Keep each function body on one line for the line-delimited runner.
CREATE OR REPLACE FUNCTION app_replica_logs_opt_in() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF EXISTS (SELECT 1 FROM app_replicas r WHERE r.replica_id = NEW.replica_id AND r.org_revision_id IS NOT NULL) AND NOT EXISTS (SELECT 1 FROM app_replicas r JOIN app_org_revisions v ON v.revision_id = r.org_revision_id JOIN app_org_app_output o ON o.org_id = v.org_id AND o.app = v.app WHERE r.replica_id = NEW.replica_id) THEN RETURN NULL; END IF; RETURN NEW; END; $$;

DROP TRIGGER IF EXISTS app_replica_logs_opt_in ON app_replica_logs;
CREATE TRIGGER app_replica_logs_opt_in BEFORE INSERT OR UPDATE ON app_replica_logs
FOR EACH ROW EXECUTE FUNCTION app_replica_logs_opt_in();

-- Deletes organization output that has expired or whose app has opted out; returns the count.
CREATE OR REPLACE FUNCTION app_purge_app_output() RETURNS integer LANGUAGE plpgsql AS $$
DECLARE purged integer; BEGIN DELETE FROM app_replica_logs l USING app_replicas r JOIN app_org_revisions v ON v.revision_id = r.org_revision_id LEFT JOIN app_org_app_output o ON o.org_id = v.org_id AND o.app = v.app WHERE l.replica_id = r.replica_id AND (o.org_id IS NULL OR l.updated_at < now() - make_interval(hours => o.retention_hours)); GET DIAGNOSTICS purged = ROW_COUNT; RETURN purged; END; $$;
