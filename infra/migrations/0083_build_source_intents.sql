-- Source operations precede app/revision creation. The parent still owns the outcome.
CREATE TABLE IF NOT EXISTS app_build_sources (
    operation_id text PRIMARY KEY REFERENCES app_managed_deployments(operation_id),
    manifest jsonb NOT NULL,
    source_sha256 text NOT NULL,
    spec jsonb NOT NULL,
    secret_versions text[] NOT NULL DEFAULT '{}'
);
-- App names are global, so a pre-creation claim must serialize across organizations.
CREATE TABLE IF NOT EXISTS app_build_targets (
    app text PRIMARY KEY,
    org_id text NOT NULL REFERENCES app_organizations(org_id),
    operation_id text NOT NULL UNIQUE REFERENCES app_managed_deployments(operation_id),
    expected_app_id text NOT NULL,
    expected_state text NOT NULL,
    baseline_revision_id text NOT NULL
);
-- Intent is durable before credential issuance. Uncertain issuance retains its bound.
CREATE TABLE IF NOT EXISTS app_registry_access (
    access_id text PRIMARY KEY,
    org_id text NOT NULL REFERENCES app_organizations(org_id),
    app text NOT NULL,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS app_registry_access_target_expiry
    ON app_registry_access(app,expires_at);
