-- ADR-102: indexes for the console's organization-scoped reads.
CREATE INDEX IF NOT EXISTS app_sessions_tenant_recent ON app_sessions (tenant_id, admitted_at DESC, session_id DESC);
CREATE INDEX IF NOT EXISTS app_events_tenant_recent ON app_events (tenant_id, event_id DESC);
CREATE INDEX IF NOT EXISTS app_events_subject ON app_events (subject, event_id);
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_name = 'app_allocations' AND column_name = 'org_id'
                 AND table_schema = current_schema()) THEN
        CREATE INDEX IF NOT EXISTS app_allocations_org_recent ON app_allocations (org_id, created_at DESC);
    END IF;
END $$;
