ALTER TABLE app_org_service_keys
    DROP CONSTRAINT IF EXISTS app_org_service_keys_scopes_check,
    ADD CONSTRAINT app_org_service_keys_scopes_check
    CHECK (cardinality(scopes) > 0 AND
           (scopes <@ ARRAY['apps:read','deploy:write','secrets:bind','logs:read','usage:read'] OR
            scopes IN (ARRAY['sessions:mint'], ARRAY['sessions:end']))) NOT VALID;

CREATE TABLE IF NOT EXISTS app_org_session_issuers (
    key_id TEXT PRIMARY KEY REFERENCES app_org_service_keys(key_id),
    org_id TEXT NOT NULL,
    app TEXT NOT NULL,
    FOREIGN KEY (org_id, app) REFERENCES app_registry(tenant_id, app)
);

CREATE TABLE IF NOT EXISTS app_session_grants (
    token_hash TEXT PRIMARY KEY,
    issuer_id TEXT NOT NULL REFERENCES app_org_session_issuers(key_id),
    org_id TEXT NOT NULL,
    app TEXT NOT NULL,
    audience TEXT NOT NULL CHECK (audience = 'app-websocket'),
    expires_at TIMESTAMPTZ NOT NULL,
    max_duration_s INTEGER NOT NULL CHECK (max_duration_s BETWEEN 1 AND 86400),
    session_id TEXT UNIQUE REFERENCES app_sessions(session_id),
    FOREIGN KEY (org_id, app) REFERENCES app_registry(tenant_id, app)
);

ALTER TABLE app_waiters ADD COLUMN IF NOT EXISTS grant_hash TEXT REFERENCES app_session_grants(token_hash);
CREATE UNIQUE INDEX IF NOT EXISTS app_waiters_grant_idx ON app_waiters (grant_hash);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS org_revision_id TEXT REFERENCES app_org_revisions(revision_id);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS allocation_id TEXT REFERENCES app_allocations(allocation_id);

-- The empty app scope caps all sessions in the organization.
CREATE TABLE IF NOT EXISTS app_org_session_limits (
    org_id TEXT NOT NULL REFERENCES app_organizations(org_id),
    app TEXT NOT NULL,
    max_held INTEGER NOT NULL CHECK (max_held > 0),
    PRIMARY KEY (org_id, app)
);
CREATE INDEX IF NOT EXISTS app_sessions_live_org_idx ON app_sessions (tenant_id, app) WHERE state<>'ended';
