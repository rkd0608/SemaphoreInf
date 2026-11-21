-- P22-A1: waiting and deployment events join the transactional outbox. A queued session and a
-- revision's lifecycle become visible to the console's live stream and ClickHouse rollups in the
-- same transaction as the state change, like sessions, replicas and allocations already are.
CREATE OR REPLACE FUNCTION app_waiter_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO app_events (kind, tenant_id, app, subject, fields)
        VALUES ('session.waiting', app_event_tenant(NEW.app), NEW.app, NEW.waiter_id,
                jsonb_build_object('reason', NEW.reason));
    ELSE
        INSERT INTO app_events (kind, tenant_id, app, subject, fields)
        VALUES ('session.waiting_ended', app_event_tenant(OLD.app), OLD.app, OLD.waiter_id, '{}'::jsonb);
    END IF;
    RETURN COALESCE(NEW, OLD);
END $$;

DROP TRIGGER IF EXISTS app_waiter_event ON app_waiters;
CREATE TRIGGER app_waiter_event AFTER INSERT OR DELETE ON app_waiters
FOR EACH ROW EXECUTE FUNCTION app_waiter_event();

CREATE OR REPLACE FUNCTION app_deployment_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' OR NEW.state IS DISTINCT FROM OLD.state THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('deployment.' || NEW.state, NEW.org_id, NEW.app, NEW.revision_id, NEW.operation_id,
                jsonb_build_object('revision', NEW.revision_id));
    END IF;
    RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS app_deployment_event ON app_org_deployment_operations;
CREATE TRIGGER app_deployment_event AFTER INSERT OR UPDATE OF state ON app_org_deployment_operations
FOR EACH ROW EXECUTE FUNCTION app_deployment_event();

CREATE OR REPLACE FUNCTION app_revision_promoted_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.active_revision_id IS DISTINCT FROM OLD.active_revision_id THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('deployment.promoted', NEW.org_id, NEW.app, NEW.active_revision_id, NEW.org_id,
                jsonb_build_object('from', OLD.active_revision_id, 'to', NEW.active_revision_id));
    END IF;
    RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS app_revision_promoted_event ON app_org_revision_state;
CREATE TRIGGER app_revision_promoted_event AFTER UPDATE OF active_revision_id ON app_org_revision_state
FOR EACH ROW EXECUTE FUNCTION app_revision_promoted_event();
