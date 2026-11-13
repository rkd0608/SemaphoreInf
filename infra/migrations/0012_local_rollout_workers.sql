-- Bind local rollout workers to revision identity, even when specs have identical digests.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_revision_id TEXT REFERENCES app_org_revisions(revision_id);
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_start_failed BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS app_replicas_org_revision ON app_replicas (app, org_revision_id, state)
WHERE org_revision_id IS NOT NULL;

ALTER TABLE app_org_deployment_operations DROP CONSTRAINT IF EXISTS app_org_deployment_operations_state_check;
ALTER TABLE app_org_deployment_operations ADD CONSTRAINT app_org_deployment_operations_state_check
CHECK (state IN ('staged','cancelled','superseded','promoted','failed'));
