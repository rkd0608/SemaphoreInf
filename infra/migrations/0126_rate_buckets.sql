-- Shared token buckets (hardening 2026-12-17): realtime admission and client-secret mint limits
-- per organization and per credential, the same across every gateway. One row per bucket;
-- a bucket is written only after its caller authenticated, so rows are bounded by real orgs
-- and keys. tokens is what is left at updated_at; refill is computed on the next take.
CREATE TABLE IF NOT EXISTS app_rate_buckets (
    bucket     TEXT PRIMARY KEY CHECK (length(bucket) BETWEEN 1 AND 200),
    tokens     DOUBLE PRECISION NOT NULL CHECK (tokens >= 0),
    updated_at TIMESTAMPTZ NOT NULL
);
-- Idle buckets are full again and can be pruned.
CREATE INDEX IF NOT EXISTS app_rate_buckets_updated ON app_rate_buckets (updated_at);
