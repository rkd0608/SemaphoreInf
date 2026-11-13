ALTER TABLE app_org_service_keys ADD COLUMN IF NOT EXISTS rotated_to TEXT REFERENCES app_org_service_keys(key_id);
ALTER TABLE app_org_audit ADD COLUMN IF NOT EXISTS result TEXT NOT NULL DEFAULT 'succeeded';
ALTER TABLE app_org_audit ADD COLUMN IF NOT EXISTS request_id TEXT;
