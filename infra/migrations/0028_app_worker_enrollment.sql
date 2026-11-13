CREATE TABLE IF NOT EXISTS app_worker_enrollment (
    allocation_id TEXT PRIMARY KEY REFERENCES app_allocations(allocation_id),
    provider_ref TEXT NOT NULL,
    challenge TEXT NOT NULL UNIQUE,
    challenge_expires_at TIMESTAMPTZ NOT NULL,
    public_key TEXT NOT NULL,
    credential_hash TEXT UNIQUE,
    credential_expires_at TIMESTAMPTZ,
    artifact_grants_issued_at TIMESTAMPTZ,
    artifact_verified_at TIMESTAMPTZ,
    CHECK ((credential_hash IS NULL) = (credential_expires_at IS NULL))
);
