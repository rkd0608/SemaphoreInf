-- Plan 38 M7: an operator returns a quarantined GPU to service in two steps. The operator asks
-- (health 'clearing': still never reserved); the host agent confirms in the same loop that
-- reports faults, after it has dropped its own record of the fault, and only if the GPU is not
-- faulting again. A fault reported meanwhile quarantines it again. Every step is audited.
ALTER TABLE app_host_devices DROP CONSTRAINT IF EXISTS app_host_devices_health_check;
ALTER TABLE app_host_devices ADD CONSTRAINT app_host_devices_health_check CHECK (health IN ('healthy','quarantined','clearing'));

CREATE TABLE IF NOT EXISTS app_host_device_events (
    event_id   bigserial PRIMARY KEY,
    host_id    text NOT NULL,
    gpu_uuid   text NOT NULL,
    event      text NOT NULL CHECK (event IN ('quarantined','clear_requested','cleared')),
    reason     text NOT NULL DEFAULT '',
    actor      text NOT NULL,
    request_id text,
    at         timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS app_host_device_events_device ON app_host_device_events (host_id, gpu_uuid, event_id);

-- The audit trail is append-only.
CREATE OR REPLACE FUNCTION app_host_device_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'app_host_device_events is append-only';
END $$;
DROP TRIGGER IF EXISTS app_host_device_events_append_only ON app_host_device_events;
CREATE TRIGGER app_host_device_events_append_only BEFORE UPDATE OR DELETE ON app_host_device_events
    FOR EACH ROW EXECUTE FUNCTION app_host_device_events_append_only();
