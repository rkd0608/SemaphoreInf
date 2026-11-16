ALTER TABLE app_org_fleet_limits ADD COLUMN IF NOT EXISTS max_staged_deployments INTEGER
    CHECK (max_staged_deployments > 0);
