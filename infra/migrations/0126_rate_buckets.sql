-- Shared token buckets (hardening 2026-12-17): realtime admission and client-secret mint limits
-- per organization and per credential, the same across every gateway. One row per bucket;
-- a bucket is written only after its caller authenticated, so rows are bounded by real orgs
-- and keys. tokens is what is left at updated_at; refill is computed on the next take.
CREATE TABLE IF NOT EXISTS app_rate_buckets (
    bucket     TEXT PRIMARY KEY CHECK (length(bucket) BETWEEN 1 AND 200),
    tokens     DOUBLE PRECISION NOT NULL CHECK (tokens >= 0),
    updated_at TIMESTAMPTZ NOT NULL
-- No index on updated_at: every take rewrites it, and an indexed column would rule out HOT
-- updates on the hottest rows. The daily prune scans this small table instead.
) WITH (fillfactor = 50, autovacuum_vacuum_scale_factor = 0.01);
