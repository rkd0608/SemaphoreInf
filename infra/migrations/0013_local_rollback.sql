-- Preserve the source of each rollback and allow current secret validity to be checked.
ALTER TABLE app_org_deployment_operations ADD COLUMN IF NOT EXISTS rollback_source_revision_id TEXT;
ALTER TABLE app_org_deployment_operations DROP CONSTRAINT IF EXISTS app_org_rollback_source;
ALTER TABLE app_org_deployment_operations ADD CONSTRAINT app_org_rollback_source
FOREIGN KEY (org_id, app, rollback_source_revision_id) REFERENCES app_org_revisions(org_id, app, revision_id);

ALTER TABLE app_org_secret_versions ADD COLUMN IF NOT EXISTS disabled_at TIMESTAMPTZ;
