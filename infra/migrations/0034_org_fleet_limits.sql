-- CORE-05b: operator-owned per-organization fleet limits. NULL means unlimited. The organization
-- is checked when the operator sets limits; the table has no foreign key so that ledger-only
-- schemas can apply it.
CREATE TABLE IF NOT EXISTS app_org_fleet_limits (
    org_id TEXT PRIMARY KEY,
    max_allocations INTEGER CHECK (max_allocations > 0),
    max_gpus INTEGER CHECK (max_gpus > 0),
    max_hourly_cost_micros BIGINT CHECK (max_hourly_cost_micros > 0),
    max_creates_per_minute INTEGER CHECK (max_creates_per_minute > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Why and when an allocation was released: operator, stale, dead or idle. Idle releases start
-- the retire cooldown.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS release_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS released_at TIMESTAMPTZ;
