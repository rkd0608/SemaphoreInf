CREATE TABLE IF NOT EXISTS app_org_artifact_preparation (
    org_id TEXT NOT NULL,
    app TEXT NOT NULL,
    revision_id TEXT NOT NULL,
    job_id TEXT NOT NULL UNIQUE,
    token_hash TEXT NOT NULL,
    spec_sha256 TEXT NOT NULL,
    artifact_sha256 TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    grants_issued_at TIMESTAMPTZ,
    prepared_at TIMESTAMPTZ,
    PRIMARY KEY (org_id, app, revision_id),
    FOREIGN KEY (org_id, app, revision_id) REFERENCES app_org_revisions(org_id, app, revision_id)
);

ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS org_id TEXT;
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS org_revision_id TEXT;
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS artifact_sha256 TEXT;
