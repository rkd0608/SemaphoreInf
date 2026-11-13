-- A prepared worker joins as its allocation's agent with the enrollment credential. The join
-- records the epoch, issues an epoch-bound agent credential and clears earlier verification.
ALTER TABLE app_worker_enrollment ADD COLUMN IF NOT EXISTS agent_epoch BIGINT;
ALTER TABLE app_worker_enrollment ADD COLUMN IF NOT EXISTS agent_token_hash TEXT UNIQUE;
ALTER TABLE app_worker_enrollment ADD COLUMN IF NOT EXISTS artifact_verified_epoch BIGINT;

-- Every path into ready (the prepared directory, the generic agent API, or a direct write)
-- passes this check when the replica's agent is a prepared allocation. The replica must carry
-- the allocation's exact revision and spec on an https endpoint with the mutual TLS identity of
-- its allocation epoch (migration 0030 adds that column). Its epoch must be the live member
-- epoch, the joined enrollment epoch and the epoch that recorded artifact verification. A refused row is
-- skipped, so callers observe ErrStateConflict. Other agents are unaffected.
-- Keep the function body on one line for the line-delimited migration runner.
CREATE OR REPLACE FUNCTION app_prepared_worker_ready() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.state <> 'ready' OR (TG_OP = 'UPDATE' AND OLD.state = 'ready') OR NOT EXISTS (SELECT 1 FROM app_allocations a WHERE a.allocation_id = NEW.agent_id AND a.org_revision_id IS NOT NULL) OR EXISTS (SELECT 1 FROM app_allocations a JOIN app_worker_enrollment e ON e.allocation_id = a.allocation_id AND e.provider_ref = a.provider_ref JOIN app_members m ON m.member_id = a.allocation_id JOIN app_org_revisions v ON v.revision_id = a.org_revision_id AND v.org_id = a.org_id AND v.app = a.app AND v.spec_sha256 = a.spec_sha256 WHERE a.allocation_id = NEW.agent_id AND a.state = 'running' AND NOT a.orphan AND NEW.app = a.app AND NEW.org_revision_id = a.org_revision_id AND NEW.spec_sha256 = a.spec_sha256 AND NEW.endpoint LIKE 'https://%' AND NEW.ingress_identity = 'semaphore://allocation/' || a.allocation_id || '/epoch/' || NEW.agent_epoch AND m.kind = 'agent' AND m.epoch = NEW.agent_epoch AND m.expires_at > now() AND e.agent_epoch = NEW.agent_epoch AND e.artifact_verified_epoch = NEW.agent_epoch AND e.artifact_verified_at IS NOT NULL) THEN RETURN NEW; END IF; RETURN NULL; END; $$;

DROP TRIGGER IF EXISTS app_prepared_worker_ready ON app_replicas;
CREATE TRIGGER app_prepared_worker_ready BEFORE INSERT OR UPDATE OF state ON app_replicas
FOR EACH ROW EXECUTE FUNCTION app_prepared_worker_ready();
