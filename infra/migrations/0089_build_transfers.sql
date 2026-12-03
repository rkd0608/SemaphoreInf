CREATE TABLE IF NOT EXISTS app_build_transfers (
    transfer_id text PRIMARY KEY,
    attempt_id text NOT NULL UNIQUE REFERENCES app_build_launches(attempt_id),
    job_id text NOT NULL REFERENCES app_build_jobs(job_id),
    fence bigint NOT NULL,
    source_hash text NOT NULL,
    output_hash text NOT NULL,
    expires_at timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting','receiving','stored','failed')),
    archive_sha256 text NOT NULL DEFAULT '',
    archive_bytes bigint NOT NULL DEFAULT 0 CHECK (archive_bytes>=0 AND archive_bytes<=8589934592),
    cleaned_at timestamptz
);
