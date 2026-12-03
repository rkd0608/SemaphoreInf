CREATE TABLE IF NOT EXISTS app_build_jobs (
    job_id text PRIMARY KEY,
    operation_id text NOT NULL UNIQUE REFERENCES app_build_sources(operation_id),
    org_id text NOT NULL REFERENCES app_organizations(org_id),
    upload_id text NOT NULL REFERENCES app_build_source_uploads(upload_id),
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','leased','lost','stopped')),
    fence bigint NOT NULL DEFAULT 0,
    lease_hash text,
    lease_until timestamptz,
    failure_code text NOT NULL DEFAULT '',
    deadline timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX IF NOT EXISTS app_build_jobs_active_org
    ON app_build_jobs(org_id) WHERE state IN ('leased','lost');
INSERT INTO app_build_jobs(job_id,operation_id,org_id,upload_id,deadline)
SELECT 'bld_'||substr(o.operation_id,5),o.operation_id,o.org_id,s.verified_upload_id,
       LEAST(o.deadline,clock_timestamp()+interval '30 minutes')
FROM app_build_sources s JOIN app_managed_deployments o USING(operation_id)
WHERE s.verified_upload_id<>'' AND o.state='running'
ON CONFLICT (operation_id) DO NOTHING;
