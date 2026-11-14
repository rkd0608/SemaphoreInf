-- CORE-06 cold-start ledger: an append-only timeline of each organization replica's startup
-- phases, state changes, gateway-path admission and first held session. The directory writes
-- it by trigger with its own clock, so every writer is covered and durations share one clock.
-- Every value is a fixed platform code; no app output or provider text is stored.
CREATE TABLE IF NOT EXISTS app_replica_timeline (
    seq         BIGSERIAL PRIMARY KEY,
    replica_id  TEXT NOT NULL REFERENCES app_replicas(replica_id) ON DELETE CASCADE,
    agent_epoch BIGINT NOT NULL,
    generation  BIGINT NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('state','phase','gateway_path','session')),
    name        TEXT NOT NULL,
    at          TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS app_replica_timeline_replica ON app_replica_timeline (replica_id, seq);

-- The step of a running recycle, reported by the worker. Startup keeps org_start_phase.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_recycle_phase TEXT;

-- Keep each function body on one line for the line-delimited migration runner.
CREATE OR REPLACE FUNCTION app_replica_timeline_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'state',NEW.state); IF NEW.org_start_phase IS NOT NULL AND NEW.state = 'starting' THEN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'phase',NEW.org_start_phase); END IF; RETURN NULL; END; $$;

CREATE OR REPLACE FUNCTION app_replica_timeline_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.state IS DISTINCT FROM OLD.state OR NEW.agent_epoch IS DISTINCT FROM OLD.agent_epoch THEN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'state',NEW.state); END IF; IF NEW.state = 'starting' AND NEW.org_start_phase IS DISTINCT FROM OLD.org_start_phase AND NEW.org_start_phase IS NOT NULL THEN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'phase',NEW.org_start_phase); END IF; IF NEW.state = 'recycling' AND NEW.org_recycle_phase IS DISTINCT FROM OLD.org_recycle_phase AND NEW.org_recycle_phase IS NOT NULL THEN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'phase',NEW.org_recycle_phase); END IF; IF NEW.gateway_path_generation = NEW.generation AND NEW.gateway_path_generation IS DISTINCT FROM OLD.gateway_path_generation THEN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'gateway_path','healthy'); END IF; IF OLD.held = 0 AND NEW.held > 0 THEN INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name) VALUES (NEW.replica_id,NEW.agent_epoch,NEW.generation,'session','held'); END IF; RETURN NULL; END; $$;

DROP TRIGGER IF EXISTS app_replica_timeline_insert ON app_replicas;
CREATE TRIGGER app_replica_timeline_insert AFTER INSERT ON app_replicas
FOR EACH ROW WHEN (NEW.org_revision_id IS NOT NULL)
EXECUTE FUNCTION app_replica_timeline_insert();

DROP TRIGGER IF EXISTS app_replica_timeline_update ON app_replicas;
CREATE TRIGGER app_replica_timeline_update AFTER UPDATE ON app_replicas
FOR EACH ROW WHEN (NEW.org_revision_id IS NOT NULL)
EXECUTE FUNCTION app_replica_timeline_update();
