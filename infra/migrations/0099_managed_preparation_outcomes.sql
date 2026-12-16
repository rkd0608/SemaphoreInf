-- R04: durable managed preparation outcomes. R06 identity/routing migration stays separate.
ALTER TABLE app_managed_deployments
 ADD COLUMN preparation_attempts integer NOT NULL DEFAULT 0 CHECK(preparation_attempts BETWEEN 0 AND 3),
 ADD COLUMN preparation_reason text NOT NULL DEFAULT '',
 ADD COLUMN preparation_retry_at timestamptz,
 ADD COLUMN preparation_lease_until timestamptz;
