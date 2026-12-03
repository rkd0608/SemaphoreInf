-- The parent tracks exact release readiness. Existing revision/rollout rows own traffic.
CREATE TABLE IF NOT EXISTS app_managed_deployments (
    operation_id text PRIMARY KEY,
    org_id text NOT NULL REFERENCES app_organizations(org_id),
    app text NOT NULL,
    app_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash text NOT NULL,
    actor_kind text NOT NULL CHECK (actor_kind IN ('human','service_key')),
    actor_id text NOT NULL,
    revision_id text NOT NULL,
    baseline_revision_id text NOT NULL,
    rollout_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('running','succeeded','failed','cancelled')),
    reason text NOT NULL DEFAULT '',
    committed boolean NOT NULL,
    session_path text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    next_check_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    deadline timestamptz NOT NULL,
    UNIQUE (org_id, idempotency_key)
);
CREATE UNIQUE INDEX IF NOT EXISTS app_managed_deployments_running_target
    ON app_managed_deployments (org_id, app) WHERE state='running';
CREATE INDEX IF NOT EXISTS app_managed_deployments_pending
    ON app_managed_deployments (next_check_at, operation_id) WHERE state='running';
