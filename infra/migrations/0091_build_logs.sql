-- Build output is untrusted customer data. Credentials and supervisor output never enter it.
ALTER TABLE app_build_sources ADD COLUMN IF NOT EXISTS hosted boolean NOT NULL DEFAULT false;
ALTER TABLE app_build_sources ADD COLUMN IF NOT EXISTS build_config_sha256 text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS app_build_logs (
    job_id text NOT NULL REFERENCES app_build_jobs(job_id),
    sequence bigint NOT NULL CHECK (sequence >= 0),
    content bytea NOT NULL CHECK (octet_length(content) BETWEEN 1 AND 4096),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(job_id, sequence)
);
