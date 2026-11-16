ALTER TABLE app_worker_enrollment
    ADD COLUMN IF NOT EXISTS private_host text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS ingress_port integer NOT NULL DEFAULT 0 CHECK (ingress_port BETWEEN 0 AND 65535),
    ADD COLUMN IF NOT EXISTS ice_udp_port integer NOT NULL DEFAULT 0 CHECK (ice_udp_port BETWEEN 0 AND 65535);
