-- CORE-06 cold-start ledger, launch half: an append-only timeline of each organization
-- allocation from recorded intent through enrollment and artifact verification. Triggers
-- write it with the directory's clock. Every value is a fixed platform code.
CREATE TABLE IF NOT EXISTS app_allocation_timeline (
    seq           BIGSERIAL PRIMARY KEY,
    allocation_id TEXT NOT NULL REFERENCES app_allocations(allocation_id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    at            TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS app_allocation_timeline_allocation ON app_allocation_timeline (allocation_id, seq);

-- Keep each function body on one line for the line-delimited migration runner.
CREATE OR REPLACE FUNCTION app_allocation_timeline_state() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,NEW.state); RETURN NULL; END; $$;

DROP TRIGGER IF EXISTS app_allocation_timeline_insert ON app_allocations;
CREATE TRIGGER app_allocation_timeline_insert AFTER INSERT ON app_allocations
FOR EACH ROW WHEN (NEW.org_revision_id IS NOT NULL)
EXECUTE FUNCTION app_allocation_timeline_state();

DROP TRIGGER IF EXISTS app_allocation_timeline_update ON app_allocations;
CREATE TRIGGER app_allocation_timeline_update AFTER UPDATE OF state ON app_allocations
FOR EACH ROW WHEN (NEW.org_revision_id IS NOT NULL AND NEW.state IS DISTINCT FROM OLD.state)
EXECUTE FUNCTION app_allocation_timeline_state();

CREATE OR REPLACE FUNCTION app_enrollment_timeline_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,'challenge_issued'); RETURN NULL; END; $$;

CREATE OR REPLACE FUNCTION app_enrollment_timeline_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.challenge IS DISTINCT FROM OLD.challenge THEN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,'challenge_issued'); END IF; IF NEW.credential_hash IS NOT NULL AND NEW.credential_hash IS DISTINCT FROM OLD.credential_hash THEN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,'credential_redeemed'); END IF; IF NEW.agent_epoch IS NOT NULL AND NEW.agent_epoch IS DISTINCT FROM OLD.agent_epoch THEN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,'agent_joined'); END IF; IF NEW.artifact_grants_issued_at IS NOT NULL AND NEW.artifact_grants_issued_at IS DISTINCT FROM OLD.artifact_grants_issued_at THEN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,'artifact_grants_issued'); END IF; IF NEW.artifact_verified_at IS NOT NULL AND (NEW.artifact_verified_at IS DISTINCT FROM OLD.artifact_verified_at OR NEW.artifact_verified_epoch IS DISTINCT FROM OLD.artifact_verified_epoch) THEN INSERT INTO app_allocation_timeline (allocation_id,name) VALUES (NEW.allocation_id,'artifact_verified'); END IF; RETURN NULL; END; $$;

DROP TRIGGER IF EXISTS app_enrollment_timeline_insert ON app_worker_enrollment;
CREATE TRIGGER app_enrollment_timeline_insert AFTER INSERT ON app_worker_enrollment
FOR EACH ROW EXECUTE FUNCTION app_enrollment_timeline_insert();

DROP TRIGGER IF EXISTS app_enrollment_timeline_update ON app_worker_enrollment;
CREATE TRIGGER app_enrollment_timeline_update AFTER UPDATE ON app_worker_enrollment
FOR EACH ROW EXECUTE FUNCTION app_enrollment_timeline_update();
