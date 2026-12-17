-- R04: durable managed preparation outcomes. R06 identity/routing migration stays separate.
ALTER TABLE app_managed_deployments
 ADD COLUMN IF NOT EXISTS preparation_attempts integer NOT NULL DEFAULT 0 CHECK(preparation_attempts BETWEEN 0 AND 3),
 ADD COLUMN IF NOT EXISTS preparation_reason text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS preparation_retry_at timestamptz,
 ADD COLUMN IF NOT EXISTS preparation_lease_until timestamptz;
