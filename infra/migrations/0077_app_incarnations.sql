-- App incarnation IDs (ADR-121). A name may be reused after its app's delete completes; each
-- creation of the name opens a new incarnation with its own app_id. History tables keep keying
-- by name and are separated by the incarnation's [created_at, deleted_at] window, which cannot
-- overlap because a delete completes only when no session, replica or allocation remains.
CREATE TABLE IF NOT EXISTS app_incarnations (
    app_id     TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL,
    app        TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    deleted_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS app_incarnations_live ON app_incarnations (app) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS app_incarnations_org_app ON app_incarnations (org_id, app, created_at);

ALTER TABLE app_registry ADD COLUMN IF NOT EXISTS app_id TEXT;

-- Existing apps become their first incarnation, starting at their oldest revision (or now).
DO $$
DECLARE has_revisions boolean := to_regclass('app_org_revisions') IS NOT NULL;
DECLARE has_state boolean := to_regclass('app_org_revision_state') IS NOT NULL;
BEGIN
  UPDATE app_registry SET app_id = 'app_' || md5(app || ':' || tenant_id || ':' || clock_timestamp()::text || random()::text)
  WHERE app_id IS NULL;
  IF has_revisions AND has_state THEN
    INSERT INTO app_incarnations (app_id, org_id, app, created_at, deleted_at)
    SELECT g.app_id, g.tenant_id, g.app,
           COALESCE((SELECT min(v.created_at) FROM app_org_revisions v WHERE v.org_id=g.tenant_id AND v.app=g.app), g.updated_at),
           CASE WHEN g.state='deleted' THEN COALESCE(st.deleted_at, g.updated_at) END
    FROM app_registry g LEFT JOIN app_org_revision_state st ON st.org_id=g.tenant_id AND st.app=g.app
    ON CONFLICT (app_id) DO NOTHING;
  ELSE
    INSERT INTO app_incarnations (app_id, org_id, app, created_at, deleted_at)
    SELECT app_id, tenant_id, app, updated_at, CASE WHEN state='deleted' THEN updated_at END FROM app_registry
    ON CONFLICT (app_id) DO NOTHING;
  END IF;
END $$;

-- Retire credentials for apps whose delete completed before this release.
DO $$
BEGIN
  IF to_regclass('app_org_service_keys') IS NOT NULL THEN
    UPDATE app_org_service_keys k SET revoked_at=clock_timestamp()
    FROM app_registry g
    WHERE g.state='deleted' AND k.org_id=g.tenant_id AND to_jsonb(k)->>'app'=g.app AND k.revoked_at IS NULL;
    IF to_regclass('app_org_session_issuers') IS NOT NULL THEN
      UPDATE app_org_service_keys k SET revoked_at=clock_timestamp()
      FROM app_org_session_issuers i JOIN app_registry g ON g.tenant_id=i.org_id AND g.app=i.app
      WHERE g.state='deleted' AND k.key_id=i.key_id AND k.revoked_at IS NULL;
    END IF;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('app_org_secret_versions')
             AND attname='disabled_at' AND NOT attisdropped) THEN
    UPDATE app_org_secret_versions v SET disabled_at=COALESCE(v.disabled_at,clock_timestamp()),sealed='\x'::bytea
    FROM app_registry g WHERE g.state='deleted' AND v.org_id=g.tenant_id AND v.app=g.app;
  END IF;
  IF to_regclass('app_org_secret_bindings') IS NOT NULL THEN
    DELETE FROM app_org_secret_bindings b USING app_registry g
    WHERE g.state='deleted' AND b.org_id=g.tenant_id AND b.app=g.app;
  END IF;
END $$;

CREATE OR REPLACE FUNCTION app_event_incarnation() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE incarnation TEXT;
BEGIN
    IF NEW.app <> '' THEN
        SELECT app_id INTO incarnation FROM app_registry WHERE app=NEW.app AND tenant_id=NEW.tenant_id;
        IF incarnation IS NOT NULL THEN
            NEW.fields := NEW.fields || jsonb_build_object('app_id', incarnation);
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION app_audit_incarnation() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    IF NEW.action LIKE 'app.%' THEN
        SELECT app_id INTO NEW.app_id FROM app_registry WHERE app=NEW.target AND tenant_id=NEW.org_id;
    END IF;
    RETURN NEW;
END $$;

DO $$
BEGIN
  IF to_regclass('app_events') IS NOT NULL THEN
    DROP TRIGGER IF EXISTS app_event_incarnation ON app_events;
    CREATE TRIGGER app_event_incarnation BEFORE INSERT ON app_events
        FOR EACH ROW EXECUTE FUNCTION app_event_incarnation();
  END IF;
  IF to_regclass('app_org_audit') IS NOT NULL THEN
    ALTER TABLE app_org_audit ADD COLUMN IF NOT EXISTS app_id TEXT;
    DROP TRIGGER IF EXISTS app_audit_incarnation ON app_org_audit;
    CREATE TRIGGER app_audit_incarnation BEFORE INSERT ON app_org_audit
        FOR EACH ROW EXECUTE FUNCTION app_audit_incarnation();
  END IF;
END $$;
