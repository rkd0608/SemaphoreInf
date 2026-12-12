ALTER TABLE app_host_assignments ADD COLUMN IF NOT EXISTS app_port integer CHECK (app_port BETWEEN 1024 AND 65535);
CREATE TABLE IF NOT EXISTS app_host_ports (
    host_id text NOT NULL REFERENCES app_worker_hosts(host_id),
    port integer NOT NULL CHECK (port BETWEEN 1024 AND 65535),
    allocation_id text NOT NULL REFERENCES app_host_assignments(allocation_id),
    role text NOT NULL CHECK (role IN ('ingress','app')),
    PRIMARY KEY (host_id,port),
    UNIQUE (allocation_id,role)
);
INSERT INTO app_host_ports(host_id,port,allocation_id,role)
SELECT host_id,port,allocation_id,'ingress' FROM app_host_assignments WHERE state<>'released'
ON CONFLICT DO NOTHING;
-- Earlier checkpoints had no executable host path or app-port binding.
-- Preserve reservations; never invent a port for an ambiguous assignment.
UPDATE app_worker_hosts SET state='quarantined',host_epoch=host_epoch+1
WHERE state<>'quarantined' AND EXISTS (SELECT 1 FROM app_host_assignments a WHERE a.host_id=app_worker_hosts.host_id AND a.app_port IS NULL AND a.state<>'released');
UPDATE app_host_assignments SET state='quarantined' WHERE app_port IS NULL AND state<>'released';
