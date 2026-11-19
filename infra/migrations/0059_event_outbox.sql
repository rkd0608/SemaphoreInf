-- ADR-101: every state change writes an event in the same transaction; a shipper copies events
-- to ClickHouse for the console's charts, and the live stream reads them here. Triggers make
-- every code path emit, including bulk settlements. Row fields are read through to_jsonb, so the
-- triggers work whichever optional columns a schema has.
CREATE TABLE IF NOT EXISTS app_events (
    event_id   BIGSERIAL PRIMARY KEY,
    at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    kind       TEXT NOT NULL,
    tenant_id  TEXT NOT NULL DEFAULT '',
    app        TEXT NOT NULL DEFAULT '',
    revision   TEXT NOT NULL DEFAULT '',
    subject    TEXT NOT NULL,
    fields     JSONB NOT NULL DEFAULT '{}'::jsonb,
    shipped_at TIMESTAMPTZ,
    -- A row ClickHouse refuses while it accepts others is set aside, so it cannot block the rest.
    quarantined_at TIMESTAMPTZ,
    ship_error TEXT
);
CREATE INDEX IF NOT EXISTS app_events_unshipped ON app_events (event_id)
    WHERE shipped_at IS NULL AND quarantined_at IS NULL;
CREATE INDEX IF NOT EXISTS app_events_at ON app_events (at);
CREATE INDEX IF NOT EXISTS app_events_scope ON app_events (tenant_id, app, event_id);

-- The organization or tenant that owns an app, or '' when the registry does not name it.
CREATE OR REPLACE FUNCTION app_event_tenant(app_name TEXT) RETURNS TEXT
LANGUAGE plpgsql STABLE AS $$
DECLARE owner TEXT;
BEGIN
    IF to_regclass('app_registry') IS NULL THEN
        RETURN '';
    END IF;
    EXECUTE 'SELECT tenant_id FROM app_registry WHERE app = $1 LIMIT 1' INTO owner USING app_name;
    RETURN COALESCE(owner, '');
END $$;

-- Sessions: admitted, moved (ADR-093), connected, ended.
CREATE OR REPLACE FUNCTION app_session_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    row_now JSONB := to_jsonb(NEW);
    revision TEXT := COALESCE(to_jsonb(NEW) ->> 'org_revision_id', '');
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.admitted', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('replica', NEW.replica_id, 'generation', NEW.generation,
                                   'gateway', NEW.gateway_id, 'admitted_at', NEW.admitted_at,
                                   'resident', (row_now ->> 'attachment_epoch') IS NOT NULL));
        RETURN NEW;
    END IF;
    IF NEW.replica_id IS DISTINCT FROM OLD.replica_id AND NEW.state = 'admitted' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.moved', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('from', OLD.replica_id, 'to', NEW.replica_id, 'generation', NEW.generation));
    END IF;
    IF NEW.state IS DISTINCT FROM OLD.state AND NEW.state = 'connected' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.connected', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('replica', NEW.replica_id, 'admitted_at', NEW.admitted_at,
                                   'started_at', NEW.started_at));
    END IF;
    IF NEW.state IS DISTINCT FROM OLD.state AND NEW.state = 'ended' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.ended', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('replica', NEW.replica_id, 'reason', COALESCE(NEW.end_reason, ''),
                                   'admitted_at', NEW.admitted_at, 'started_at', NEW.started_at,
                                   'ended_at', NEW.ended_at,
                                   'connected', NEW.started_at IS NOT NULL,
                                   'moved', (row_now ->> 'rerouted_from') IS NOT NULL));
    END IF;
    RETURN NEW;
END $$;

-- Replicas: each state change, and a suspect mark (ADR-093).
CREATE OR REPLACE FUNCTION app_replica_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    row_now JSONB := to_jsonb(NEW);
    revision TEXT := COALESCE(to_jsonb(NEW) ->> 'org_revision_id', '');
BEGIN
    IF TG_OP = 'INSERT' OR NEW.state IS DISTINCT FROM OLD.state THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('replica.' || NEW.state, app_event_tenant(NEW.app), NEW.app, revision, NEW.replica_id,
                jsonb_build_object('worker', NEW.agent_id, 'generation', NEW.generation,
                                   'from', CASE WHEN TG_OP = 'UPDATE' THEN OLD.state END,
                                   'capacity', NEW.capacity, 'held', NEW.held));
    END IF;
    IF TG_OP = 'UPDATE' AND (row_now ->> 'suspect_at') IS NOT NULL
       AND (row_now ->> 'suspect_at') IS DISTINCT FROM (to_jsonb(OLD) ->> 'suspect_at') THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('replica.suspect', app_event_tenant(NEW.app), NEW.app, revision, NEW.replica_id,
                jsonb_build_object('worker', NEW.agent_id, 'generation', NEW.generation,
                                   'reason', row_now ->> 'suspect_reason'));
    END IF;
    RETURN NEW;
END $$;

-- Allocations (workers): each ledger state change, with its release reason.
CREATE OR REPLACE FUNCTION app_allocation_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE row_now JSONB := to_jsonb(NEW);
BEGIN
    IF TG_OP = 'INSERT' OR NEW.state IS DISTINCT FROM OLD.state THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('worker.' || NEW.state,
                COALESCE(row_now ->> 'org_id', app_event_tenant(NEW.app)), NEW.app,
                COALESCE(row_now ->> 'org_revision_id', ''), NEW.allocation_id,
                jsonb_build_object('cluster', NEW.cluster,
                                   'from', CASE WHEN TG_OP = 'UPDATE' THEN OLD.state END,
                                   'release_reason', COALESCE(row_now ->> 'release_reason', ''),
                                   'profile', COALESCE(row_now ->> 'profile_id', ''),
                                   'placement', COALESCE(row_now ->> 'placement', ''),
                                   'orphan', NEW.orphan));
    END IF;
    RETURN NEW;
END $$;

-- No code deletes these rows today; if a deletion ever happens it is recorded, not lost.
CREATE OR REPLACE FUNCTION app_row_deleted_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    row_old JSONB := to_jsonb(OLD);
    subject TEXT := COALESCE(row_old ->> 'session_id', row_old ->> 'replica_id', row_old ->> 'allocation_id', '');
BEGIN
    INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
    VALUES (TG_ARGV[0] || '.deleted',
            COALESCE(row_old ->> 'tenant_id', row_old ->> 'org_id', app_event_tenant(row_old ->> 'app')),
            COALESCE(row_old ->> 'app', ''), COALESCE(row_old ->> 'org_revision_id', ''), subject,
            jsonb_build_object('state', row_old ->> 'state'));
    RETURN OLD;
END $$;

DROP TRIGGER IF EXISTS app_session_deleted ON app_sessions;
CREATE TRIGGER app_session_deleted AFTER DELETE ON app_sessions
    FOR EACH ROW EXECUTE FUNCTION app_row_deleted_event('session');
DROP TRIGGER IF EXISTS app_replica_deleted ON app_replicas;
CREATE TRIGGER app_replica_deleted AFTER DELETE ON app_replicas
    FOR EACH ROW EXECUTE FUNCTION app_row_deleted_event('replica');
DROP TRIGGER IF EXISTS app_session_events ON app_sessions;
CREATE TRIGGER app_session_events AFTER INSERT OR UPDATE ON app_sessions
    FOR EACH ROW EXECUTE FUNCTION app_session_event();
DROP TRIGGER IF EXISTS app_replica_events ON app_replicas;
CREATE TRIGGER app_replica_events AFTER INSERT OR UPDATE ON app_replicas
    FOR EACH ROW EXECUTE FUNCTION app_replica_event();
DO $$
BEGIN
    IF to_regclass('app_allocations') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS app_allocation_events ON app_allocations;
        CREATE TRIGGER app_allocation_events AFTER INSERT OR UPDATE ON app_allocations
            FOR EACH ROW EXECUTE FUNCTION app_allocation_event();
        DROP TRIGGER IF EXISTS app_allocation_deleted ON app_allocations;
        CREATE TRIGGER app_allocation_deleted AFTER DELETE ON app_allocations
            FOR EACH ROW EXECUTE FUNCTION app_row_deleted_event('worker');
    END IF;
END $$;
