-- Plan 38 M4: a GPU that faults is quarantined on its own and never reserved again until an
-- operator clears it. The quarantine outlives host epochs; the row is keyed by host and UUID.
ALTER TABLE app_host_devices ADD COLUMN IF NOT EXISTS health text NOT NULL DEFAULT 'healthy';
ALTER TABLE app_host_devices DROP CONSTRAINT IF EXISTS app_host_devices_health_check;
ALTER TABLE app_host_devices ADD CONSTRAINT app_host_devices_health_check CHECK (health IN ('healthy','quarantined'));
ALTER TABLE app_host_devices ADD COLUMN IF NOT EXISTS health_reason text NOT NULL DEFAULT '';
ALTER TABLE app_host_devices ADD COLUMN IF NOT EXISTS health_changed_at timestamptz;
