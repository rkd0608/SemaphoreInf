-- Only events that add/free capacity notify; taking a slot never notifies.
CREATE OR REPLACE FUNCTION app_notify_replica_capacity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.state = 'ready' AND (
    OLD.state IS DISTINCT FROM NEW.state OR NEW.held < OLD.held OR
    NEW.gateway_path_generation IS DISTINCT FROM OLD.gateway_path_generation
  ) THEN
    PERFORM pg_notify('app_capacity', NEW.app);
  END IF;
  RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS app_replica_capacity_wakeup ON app_replicas;
CREATE TRIGGER app_replica_capacity_wakeup AFTER UPDATE ON app_replicas FOR EACH ROW EXECUTE FUNCTION app_notify_replica_capacity();

CREATE OR REPLACE FUNCTION app_notify_registry_capacity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.state IS DISTINCT FROM OLD.state OR NEW.spec_sha256 IS DISTINCT FROM OLD.spec_sha256 THEN
    PERFORM pg_notify('app_capacity', NEW.app);
  END IF;
  RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS app_registry_capacity_wakeup ON app_registry;
CREATE TRIGGER app_registry_capacity_wakeup AFTER UPDATE ON app_registry FOR EACH ROW EXECUTE FUNCTION app_notify_registry_capacity();

CREATE OR REPLACE FUNCTION app_notify_quota_capacity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    PERFORM pg_notify('app_capacity', OLD.app);
  ELSIF TG_OP = 'UPDATE' AND OLD.max_held IS NOT NULL AND (NEW.max_held IS NULL OR NEW.max_held > OLD.max_held) THEN
    PERFORM pg_notify('app_capacity', NEW.app);
  END IF;
  RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS app_quota_capacity_wakeup ON app_org_session_limits;
CREATE TRIGGER app_quota_capacity_wakeup AFTER UPDATE OR DELETE ON app_org_session_limits FOR EACH ROW EXECUTE FUNCTION app_notify_quota_capacity();

CREATE OR REPLACE FUNCTION app_notify_org_capacity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.state = 'ended' AND OLD.state IS DISTINCT FROM NEW.state AND EXISTS (
    SELECT 1 FROM app_org_session_limits WHERE org_id=NEW.tenant_id AND app=''
  ) THEN
    PERFORM pg_notify('app_capacity', '');
  END IF;
  RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS app_org_capacity_wakeup ON app_sessions;
CREATE TRIGGER app_org_capacity_wakeup AFTER UPDATE ON app_sessions FOR EACH ROW EXECUTE FUNCTION app_notify_org_capacity();
