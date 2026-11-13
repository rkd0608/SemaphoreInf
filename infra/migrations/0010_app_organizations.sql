-- ADR-063: additive local organization authority. Legacy keys stay in app_api_keys.
CREATE TABLE IF NOT EXISTS app_local_identities (
    subject TEXT PRIMARY KEY,
    email   TEXT NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS app_local_human_sessions (
    token_hash TEXT PRIMARY KEY,
    subject    TEXT NOT NULL REFERENCES app_local_identities(subject),
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS app_organizations (
    org_id     TEXT PRIMARY KEY REFERENCES app_tenants(tenant_id),
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS app_org_members (
    org_id  TEXT NOT NULL REFERENCES app_organizations(org_id),
    subject TEXT NOT NULL REFERENCES app_local_identities(subject),
    role    TEXT NOT NULL CHECK (role IN ('owner','admin','developer','viewer')),
    PRIMARY KEY (org_id, subject)
);

CREATE INDEX IF NOT EXISTS app_org_members_subject ON app_org_members (subject, org_id);

CREATE TABLE IF NOT EXISTS app_org_invites (
    invite_id   TEXT PRIMARY KEY,
    org_id      TEXT NOT NULL REFERENCES app_organizations(org_id),
    token_hash  TEXT NOT NULL UNIQUE,
    email       TEXT NOT NULL,
    role        TEXT NOT NULL CHECK (role IN ('admin','developer','viewer')),
    invited_by  TEXT NOT NULL REFERENCES app_local_identities(subject),
    expires_at  TIMESTAMPTZ NOT NULL,
    redeemed_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS app_org_service_keys (
    key_id     TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES app_organizations(org_id),
    token_hash TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL,
    scopes     TEXT[] NOT NULL CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['apps:read','deploy:write','secrets:bind']),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS app_org_secret_versions (
    version_id TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES app_organizations(org_id),
    app        TEXT NOT NULL,
    name       TEXT NOT NULL,
    sealed     BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, app, version_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS app_registry_tenant_app ON app_registry (tenant_id, app);

CREATE TABLE IF NOT EXISTS app_org_secret_bindings (
    org_id     TEXT NOT NULL,
    app        TEXT NOT NULL,
    version_id TEXT NOT NULL,
    PRIMARY KEY (org_id, app, version_id),
    FOREIGN KEY (org_id, app) REFERENCES app_registry(tenant_id, app),
    FOREIGN KEY (org_id, app, version_id) REFERENCES app_org_secret_versions(org_id, app, version_id)
);

CREATE TABLE IF NOT EXISTS app_org_audit (
    event_id   BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES app_organizations(org_id),
    actor_kind TEXT NOT NULL,
    actor_id   TEXT NOT NULL,
    action     TEXT NOT NULL,
    target     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS app_org_audit_recent ON app_org_audit (org_id, event_id DESC);
