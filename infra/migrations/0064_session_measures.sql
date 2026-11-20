-- ADR-107: the gateway's per-session measurements, from message boundaries only. The session's
-- end event carries them to the time-series store; the live view reads the first output here.
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS first_output_ms INTEGER CHECK (first_output_ms >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS first_response_ms INTEGER CHECK (first_response_ms >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS replies INTEGER CHECK (replies >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS reply_p50_ms INTEGER CHECK (reply_p50_ms >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS reply_p95_ms INTEGER CHECK (reply_p95_ms >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS reply_max_ms INTEGER CHECK (reply_max_ms >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS max_stall_ms INTEGER CHECK (max_stall_ms >= 0);
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS reply_ms JSONB;
CREATE INDEX IF NOT EXISTS app_sessions_first_output ON app_sessions (tenant_id, admitted_at) WHERE first_output_ms IS NOT NULL;

-- Sessions: admitted, moved (ADR-093), connected, ended.
CREATE OR REPLACE FUNCTION app_session_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    row_now JSONB := to_jsonb(NEW);
    revision TEXT := COALESCE(to_jsonb(NEW) ->> 'org_revision_id', '');
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.admitted', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('replica', NEW.replica_id, 'generation', NEW.generation,
                                   'gateway', NEW.gateway_id, 'admitted_at', NEW.admitted_at,
                                   'resident', (row_now ->> 'attachment_epoch') IS NOT NULL));
        RETURN NEW;
    END IF;
    IF NEW.replica_id IS DISTINCT FROM OLD.replica_id AND NEW.state = 'admitted' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.moved', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('from', OLD.replica_id, 'to', NEW.replica_id, 'generation', NEW.generation));
    END IF;
    IF NEW.state IS DISTINCT FROM OLD.state AND NEW.state = 'connected' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.connected', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('replica', NEW.replica_id, 'admitted_at', NEW.admitted_at,
                                   'started_at', NEW.started_at));
    END IF;
    IF NEW.state IS DISTINCT FROM OLD.state AND NEW.state = 'ended' THEN
        INSERT INTO app_events (kind, tenant_id, app, revision, subject, fields)
        VALUES ('session.ended', NEW.tenant_id, NEW.app, revision, NEW.session_id,
                jsonb_build_object('replica', NEW.replica_id, 'reason', COALESCE(NEW.end_reason, ''),
                                   'admitted_at', NEW.admitted_at, 'started_at', NEW.started_at,
                                   'ended_at', NEW.ended_at,
                                   'connected', NEW.started_at IS NOT NULL,
                                   'moved', (row_now ->> 'rerouted_from') IS NOT NULL)
                || jsonb_strip_nulls(jsonb_build_object(
                                   'first_output_ms', (row_now ->> 'first_output_ms')::int,
                                   'first_response_ms', (row_now ->> 'first_response_ms')::int,
                                   'replies', (row_now ->> 'replies')::int,
                                   'reply_p50_ms', (row_now ->> 'reply_p50_ms')::int,
                                   'reply_p95_ms', (row_now ->> 'reply_p95_ms')::int,
                                   'reply_max_ms', (row_now ->> 'reply_max_ms')::int,
                                   'max_stall_ms', (row_now ->> 'max_stall_ms')::int)));
    END IF;
    RETURN NEW;
END $$;


-- ADR-107: each worker's latest GPU reading from its agent, with a short trend for the console.
-- One row per worker, replaced in place; rows for workers gone a day are removed on write.
CREATE TABLE IF NOT EXISTS app_worker_gpu (
    allocation_id TEXT PRIMARY KEY,
    agent_epoch   BIGINT NOT NULL,
    sampled_at    TIMESTAMPTZ NOT NULL,
    gpus          JSONB NOT NULL,
    history       JSONB NOT NULL DEFAULT '[]'::jsonb
);
CREATE INDEX IF NOT EXISTS app_worker_gpu_sampled ON app_worker_gpu (sampled_at);
