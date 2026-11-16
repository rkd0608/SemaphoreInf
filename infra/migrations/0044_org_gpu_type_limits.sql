ALTER TABLE app_org_fleet_limits ADD COLUMN IF NOT EXISTS max_gpus_by_type JSONB
    NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(max_gpus_by_type) = 'object');
