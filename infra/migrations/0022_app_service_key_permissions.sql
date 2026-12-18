-- Existing app readers also had access to logs and usage. Preserve that authority on upgrade
-- and on rotation. Replaying this migration must never grant it to newer keys.
ALTER TABLE app_org_service_keys ADD COLUMN IF NOT EXISTS legacy_apps_read BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE app_org_service_keys ALTER COLUMN legacy_apps_read SET DEFAULT false;
ALTER TABLE app_org_service_keys ADD COLUMN IF NOT EXISTS last_used_at TIMESTAMPTZ;
ALTER TABLE app_org_service_keys ADD COLUMN IF NOT EXISTS app TEXT;
ALTER TABLE app_org_service_keys
    DROP CONSTRAINT IF EXISTS app_org_service_keys_app_fkey,
    ADD CONSTRAINT app_org_service_keys_app_fkey FOREIGN KEY (org_id, app) REFERENCES app_registry(tenant_id, app),
    DROP CONSTRAINT IF EXISTS app_org_service_keys_app_scopes_check,
    ADD CONSTRAINT app_org_service_keys_app_scopes_check CHECK (
        CASE WHEN scopes = ARRAY['sessions:end'] THEN app IS NOT NULL
             ELSE app IS NULL OR scopes <@ ARRAY['logs:read','usage:read'] END),
    DROP CONSTRAINT IF EXISTS app_org_service_keys_scopes_check,
    ADD CONSTRAINT app_org_service_keys_scopes_check CHECK (cardinality(scopes) > 0 AND
        (scopes <@ ARRAY['apps:read','deploy:write','secrets:bind','logs:read','usage:read'] OR
         scopes IN (ARRAY['sessions:mint'], ARRAY['sessions:end']))) NOT VALID;
