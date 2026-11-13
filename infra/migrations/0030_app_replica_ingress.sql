-- A prepared worker's replica carries the ingress identity its mutual TLS certificate binds:
-- semaphore://allocation/{allocation}/epoch/{epoch}. Gateways dial such replicas only over
-- mutual TLS and accept only that identity. Other replicas leave it NULL.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS ingress_identity TEXT;

-- A gateway probes the declared health path through that mutual TLS route before such a
-- replica is admittable. The probe applies to one generation: a recycle needs a new probe.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS gateway_path_generation BIGINT;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS gateway_path_checked_at TIMESTAMPTZ;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS gateway_path_failure TEXT;
-- When the spec declares a native probe, its exchange must also pass before admission. Its own
-- generation records that the workload served usefully, separately from the health path.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS native_probe_generation BIGINT;
