-- Host capacity is separate from app allocations. Nothing here enables host scheduling.
ALTER TABLE app_members DROP CONSTRAINT IF EXISTS app_members_kind_check;
ALTER TABLE app_members ADD CONSTRAINT app_members_kind_check CHECK (kind IN ('agent','gateway','controller','host'));

CREATE TABLE IF NOT EXISTS app_worker_host_pools (
    pool text PRIMARY KEY,
    limits_sha256 text NOT NULL,
    limits jsonb NOT NULL
);

CREATE TABLE IF NOT EXISTS app_worker_hosts (
    host_id text PRIMARY KEY,
    pool text NOT NULL REFERENCES app_worker_host_pools(pool),
    org_id text NOT NULL REFERENCES app_organizations(org_id),
    provider text NOT NULL,
    profile text NOT NULL,
    placement text NOT NULL,
    intent_sha256 text NOT NULL,
    spec jsonb NOT NULL,
    controller_id text NOT NULL REFERENCES app_members(member_id),
    controller_epoch bigint NOT NULL CHECK (controller_epoch > 0),
    host_epoch bigint NOT NULL DEFAULT 1 CHECK (host_epoch > 0),
    agent_epoch bigint,
    state text NOT NULL DEFAULT 'intent' CHECK (state IN ('intent','unknown','booting','ready','draining','quarantined','retired')),
    create_issued_at timestamptz,
    create_operation text NOT NULL DEFAULT '',
    provider_ref text,
    assignment_sequence bigint NOT NULL DEFAULT 0 CHECK (assignment_sequence >= 0),
    cpu_milli bigint NOT NULL CHECK (cpu_milli > 0),
    memory_bytes bigint NOT NULL CHECK (memory_bytes > 0),
    disk_bytes bigint NOT NULL CHECK (disk_bytes > 0),
    gpu_count integer NOT NULL CHECK (gpu_count BETWEEN 0 AND 16),
    hourly_cost_micros bigint NOT NULL CHECK (hourly_cost_micros >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS app_worker_host_ref ON app_worker_hosts(provider,placement,provider_ref) WHERE provider_ref IS NOT NULL;
CREATE INDEX IF NOT EXISTS app_worker_host_pool ON app_worker_hosts(pool,org_id,state);

CREATE TABLE IF NOT EXISTS app_host_assignments (
    allocation_id text PRIMARY KEY REFERENCES app_allocations(allocation_id),
    host_id text NOT NULL REFERENCES app_worker_hosts(host_id),
    host_epoch bigint NOT NULL CHECK (host_epoch > 0),
    assignment_epoch bigint NOT NULL CHECK (assignment_epoch > 0),
    request_sha256 text NOT NULL,
    container_name text NOT NULL,
    state text NOT NULL CHECK (state IN ('pending','running','releasing','quarantined','released')),
    cpu_milli bigint NOT NULL CHECK (cpu_milli > 0),
    memory_bytes bigint NOT NULL CHECK (memory_bytes > 0),
    disk_bytes bigint NOT NULL CHECK (disk_bytes > 0),
    port integer NOT NULL CHECK (port BETWEEN 1024 AND 65535),
    gpu_uuids text[] NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS app_host_assignment_port ON app_host_assignments(host_id,port) WHERE state <> 'released';
CREATE UNIQUE INDEX IF NOT EXISTS app_host_assignment_container ON app_host_assignments(host_id,container_name);
CREATE INDEX IF NOT EXISTS app_host_assignments_live ON app_host_assignments(host_id,state);

CREATE TABLE IF NOT EXISTS app_host_devices (
    host_id text NOT NULL REFERENCES app_worker_hosts(host_id),
    gpu_uuid text NOT NULL,
    allocation_id text REFERENCES app_host_assignments(allocation_id),
    PRIMARY KEY (host_id,gpu_uuid)
);
