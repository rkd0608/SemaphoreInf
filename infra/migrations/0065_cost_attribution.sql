-- P22-A5 (ADR-108): period spend budgets and the read path for attributed cost. Cost itself is
-- derived from the allocation ledger, the frozen reservation price and settled usage, so there
-- is no second cost table that can drift. A budget is organization-wide (`app` = '') or per app.
CREATE TABLE IF NOT EXISTS app_org_cost_budgets (
    org_id          TEXT NOT NULL REFERENCES app_organizations(org_id) ON DELETE CASCADE,
    app             TEXT NOT NULL DEFAULT '',
    limit_micros    BIGINT NOT NULL CHECK (limit_micros > 0),
    alert_percent   INTEGER NOT NULL DEFAULT 80 CHECK (alert_percent BETWEEN 1 AND 100),
    -- The period and level already alerted, so a restart or a second controller never repeats it.
    alerted_period  TEXT NOT NULL DEFAULT '',
    alerted_percent INTEGER NOT NULL DEFAULT 0,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (org_id, app)
);

-- The indexes are additive and guarded: a test schema built from a narrower migration list may
-- not have the columns yet, and a missing optional index must never fail a migration.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema=current_schema() AND table_name='app_sessions' AND column_name='allocation_id') THEN
        EXECUTE 'CREATE INDEX IF NOT EXISTS app_sessions_allocation ON app_sessions (allocation_id) WHERE allocation_id IS NOT NULL';
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema=current_schema() AND table_name='app_allocations' AND column_name='org_id') THEN
        EXECUTE 'CREATE INDEX IF NOT EXISTS app_allocations_org_window ON app_allocations (org_id, created_at) WHERE org_id IS NOT NULL';
    END IF;
END $$;
