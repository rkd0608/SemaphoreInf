CREATE INDEX IF NOT EXISTS app_allocations_org_turn_idx
    ON app_allocations (cluster, org_id, created_at DESC)
    WHERE org_id IS NOT NULL AND NOT orphan;
