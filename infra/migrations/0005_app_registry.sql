-- ADR-058: tenants, hashed API keys and the deployed app registry.
CREATE TABLE IF NOT EXISTS app_tenants (
    tenant_id   TEXT PRIMARY KEY,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Only the SHA-256 of a key is stored. The plaintext is shown once, at creation.
CREATE TABLE IF NOT EXISTS app_api_keys (
    key_hash    TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL REFERENCES app_tenants(tenant_id),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at  TIMESTAMPTZ
);

-- App names are global because they form the session URL. registry_auth is AES-GCM ciphertext.
CREATE TABLE IF NOT EXISTS app_registry (
    app           TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES app_tenants(tenant_id),
    spec          JSONB NOT NULL,
    spec_sha256   TEXT NOT NULL,
    version       BIGINT NOT NULL CHECK (version > 0),
    state         TEXT NOT NULL CHECK (state IN ('active','deleted')),
    registry_auth BYTEA,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Bounded output tail per replica, pushed by its agent.
CREATE TABLE IF NOT EXISTS app_replica_logs (
    replica_id  TEXT PRIMARY KEY REFERENCES app_replicas(replica_id),
    tail        TEXT NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
