CREATE TABLE IF NOT EXISTS app_host_enrollment (
    host_id text PRIMARY KEY REFERENCES app_worker_hosts(host_id),
    host_epoch bigint NOT NULL,
    provider_ref text NOT NULL,
    public_key text NOT NULL,
    inventory_sha256 text NOT NULL,
    inventory jsonb,
    challenge text NOT NULL UNIQUE,
    challenge_expires_at timestamptz NOT NULL,
    proposed_agent_epoch bigint NOT NULL,
    redeemed_at timestamptz,
    host_token_hash text UNIQUE,
    private_host text,
    CHECK ((redeemed_at IS NULL) = (host_token_hash IS NULL))
);
