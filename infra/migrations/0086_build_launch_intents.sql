CREATE TABLE IF NOT EXISTS app_build_launches (
    job_id text PRIMARY KEY REFERENCES app_build_jobs(job_id),
    fence bigint NOT NULL,
    attempt_id text NOT NULL UNIQUE,
    state text NOT NULL CHECK (state IN ('launching','running','unknown','stop_requested','stopped')),
    provider_handle text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
