ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_start_phase TEXT;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_start_reason TEXT;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_start_failed_at TIMESTAMPTZ;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_start_tail TEXT;

CREATE INDEX IF NOT EXISTS app_replicas_org_start_failure
ON app_replicas (org_revision_id, org_start_failed_at DESC, replica_id DESC)
WHERE org_start_failed_at IS NOT NULL;

-- Lease expiry and epoch replacement both fence replicas through the generic directory.
-- Record the last checkpoint in the same transaction that observes the startup was lost.
-- Keep the function body on one line for the line-delimited migration runner.
CREATE OR REPLACE FUNCTION app_record_local_startup_loss() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN NEW.org_start_failed := true; NEW.org_start_reason := 'worker_lost'; NEW.org_start_failed_at := clock_timestamp(); RETURN NEW; END; $$;

DROP TRIGGER IF EXISTS app_local_startup_loss ON app_replicas;
CREATE TRIGGER app_local_startup_loss BEFORE UPDATE OF state ON app_replicas
FOR EACH ROW WHEN (OLD.state = 'starting' AND NEW.state = 'lost'
    AND OLD.org_revision_id IS NOT NULL AND OLD.org_start_phase IS NOT NULL)
EXECUTE FUNCTION app_record_local_startup_loss();
