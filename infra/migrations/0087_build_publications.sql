CREATE TABLE IF NOT EXISTS app_build_publications (
    job_id text PRIMARY KEY REFERENCES app_build_jobs(job_id),
    operation_id text NOT NULL UNIQUE REFERENCES app_build_sources(operation_id),
    attempt_id text NOT NULL UNIQUE REFERENCES app_build_launches(attempt_id),
    fence bigint NOT NULL,
    upload_id text NOT NULL REFERENCES app_build_source_uploads(upload_id),
    source_sha256 text NOT NULL,
    tag text NOT NULL UNIQUE,
    receipt jsonb NOT NULL,
    published_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
ALTER TABLE app_registry_access ADD COLUMN IF NOT EXISTS build_job_id text REFERENCES app_build_jobs(job_id);
