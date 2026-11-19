-- ADR-104: a verified worker route is private (inside the platform network) or public with
-- gateway-only ingress (Nebius). The reach is stored with the route it qualifies.
ALTER TABLE app_worker_enrollment ADD COLUMN IF NOT EXISTS route_public BOOLEAN NOT NULL DEFAULT false;
