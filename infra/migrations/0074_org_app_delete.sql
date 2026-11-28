-- Organization app delete with drain and confirmed retirement (Plan 26 J3c).
-- delete_requested_at starts the drain; deleted_at records confirmed retirement, written only
-- once no session, replica or allocation of the app remains. repository_deleted_at records that
-- the app's platform-registry repository was removed (ADR-118), so a failed removal is retried.
ALTER TABLE app_org_revision_state
    ADD COLUMN IF NOT EXISTS delete_requested_at   TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS deleted_at            TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS repository_deleted_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS app_org_revision_state_deleting
    ON app_org_revision_state (delete_requested_at)
    WHERE delete_requested_at IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS app_org_revision_state_repository_pending
    ON app_org_revision_state (deleted_at)
    WHERE deleted_at IS NOT NULL AND repository_deleted_at IS NULL;
