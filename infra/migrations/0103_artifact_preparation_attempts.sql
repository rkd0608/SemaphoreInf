-- The API prepares weights for every active or desired revision on its own (no operator step).
-- A revision gets three attempts with backoff; the last failure stays visible in app status.
ALTER TABLE app_org_artifact_preparation
 ADD COLUMN IF NOT EXISTS attempts integer NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS failure_reason text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS retry_at timestamptz;
