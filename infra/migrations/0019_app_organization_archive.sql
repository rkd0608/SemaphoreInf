ALTER TABLE app_organizations ADD COLUMN IF NOT EXISTS archive_requested_at TIMESTAMPTZ;
ALTER TABLE app_organizations ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS app_org_archive_pending ON app_organizations (archive_requested_at, org_id)
    WHERE archive_requested_at IS NOT NULL AND archived_at IS NULL;
