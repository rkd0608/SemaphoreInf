-- Plan 39 B8 (docs/plan/39-b8-dedicated-billing.md §9): a customer GPU app is charged per
-- GPU-second from replica ready to allocation release, from prepaid credit (migration 0096).
-- Amounts are integer micro-USD. Nothing is charged until an operator sets an organization's
-- compute_billing_from: customers running today get notice before charging starts.

-- Customer price list. A price is immutable once written; a change is a new row with a later
-- effective_from. The reviewed cost it was set against is kept beside it, and the 40% gross
-- margin floor (§9 Q3) holds in the schema: (price - cost) / price >= 0.4, i.e. 3 price >= 5 cost.
CREATE TABLE IF NOT EXISTS app_gpu_prices (
    price_id                 TEXT PRIMARY KEY,
    gpu_type                 TEXT NOT NULL CHECK (gpu_type <> ''),
    micros_per_gpu_hour      BIGINT NOT NULL CHECK (micros_per_gpu_hour > 0 AND micros_per_gpu_hour <= 1000000000),
    cost_micros_per_gpu_hour BIGINT NOT NULL CHECK (cost_micros_per_gpu_hour > 0),
    effective_from           TIMESTAMPTZ NOT NULL,
    note                     TEXT NOT NULL DEFAULT '',
    created_at               TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    CHECK (3 * micros_per_gpu_hour >= 5 * cost_micros_per_gpu_hour),
    UNIQUE (gpu_type, effective_from)
);

-- NULL: the organization's GPU time is not charged (the default for every organization,
-- including Semafore's own, whose catalog models are billed per connected second instead).
ALTER TABLE app_organizations ADD COLUMN IF NOT EXISTS compute_billing_from TIMESTAMPTZ;

-- Billing state per allocation. billable_from is the first time one of its replicas was ready;
-- billed_until is the end of the last charged interval; the price is frozen when billing starts.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS billable_from TIMESTAMPTZ;
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS billed_until TIMESTAMPTZ;
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS billing_price_id TEXT REFERENCES app_gpu_prices(price_id);
CREATE INDEX IF NOT EXISTS app_allocations_billable ON app_allocations (org_id) WHERE billable_from IS NOT NULL;

-- released_at: when the allocation first reached a terminal state, written once. Billing ends
-- there, never at updated_at, which other writers (epoch bumps, detail) move on terminal rows.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS released_at TIMESTAMPTZ;
CREATE OR REPLACE FUNCTION app_allocation_released_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.released_at IS NULL AND NEW.state IN ('terminated','absent','failed') THEN IF TG_OP = 'INSERT' THEN NEW.released_at := NEW.updated_at; ELSIF OLD.state IN ('terminated','absent','failed') THEN NEW.released_at := OLD.updated_at; ELSE NEW.released_at := clock_timestamp(); END IF; END IF; RETURN NEW; END; $$;
DROP TRIGGER IF EXISTS app_allocation_released_at ON app_allocations;
CREATE TRIGGER app_allocation_released_at BEFORE INSERT OR UPDATE ON app_allocations
FOR EACH ROW EXECUTE FUNCTION app_allocation_released_at();

-- Every path into ready (prepared or generic agents) writes app_replicas; only rows the readiness
-- checks let through reach this AFTER trigger. Keep the body on one line for the migration runner.
CREATE OR REPLACE FUNCTION app_allocation_billable_from() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN UPDATE app_allocations SET billable_from = clock_timestamp() WHERE allocation_id = NEW.agent_id AND billable_from IS NULL AND org_id IS NOT NULL; RETURN NULL; END; $$;

DROP TRIGGER IF EXISTS app_allocation_billable_from ON app_replicas;
CREATE TRIGGER app_allocation_billable_from AFTER INSERT OR UPDATE OF state ON app_replicas
FOR EACH ROW WHEN (NEW.state = 'ready')
EXECUTE FUNCTION app_allocation_billable_from();

-- Out of credit (§9 Q4): warn, then a 15-minute grace at zero balance with the shortfall owed
-- and taken from the next top-up, then suspend. So the balance may go negative, by at most the
-- grace period's GPU time. Model API holds still need available credit (ReserveCredit checks it).
-- credit_limit_micros is room for approved postpaid organizations later (§9 Q5); 0 = prepaid.
ALTER TABLE app_org_credit_accounts
    DROP CONSTRAINT IF EXISTS app_org_credit_accounts_balance_micros_check,
    DROP CONSTRAINT IF EXISTS app_org_credit_accounts_held_micros_check,
    DROP CONSTRAINT IF EXISTS app_org_credit_accounts_check;
ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS credit_limit_micros BIGINT NOT NULL DEFAULT 0 CHECK (credit_limit_micros >= 0);
ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS compute_low_warned_at TIMESTAMPTZ;
ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS compute_grace_started_at TIMESTAMPTZ;
ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS compute_suspended_at TIMESTAMPTZ;
ALTER TABLE app_org_credit_accounts DROP CONSTRAINT IF EXISTS app_org_credit_accounts_held_nonnegative;
ALTER TABLE app_org_credit_accounts ADD CONSTRAINT app_org_credit_accounts_held_nonnegative CHECK (held_micros >= 0);

-- The ledger learns compute charges; ref compute:<allocation>:<billed_until unix ms> makes a
-- repeated or concurrent meter tick a no-op through the existing (org_id, ref) unique index.
-- Replaced only when it lacks a kind, so a boot neither rescans the ledger under an exclusive lock
-- nor races another booting host. 'session' is migration 0113's realtime session charge.
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'app_org_credit_entries'::regclass AND conname = 'app_org_credit_entries_kind_check' AND pg_get_constraintdef(oid) LIKE '%session%') THEN ALTER TABLE app_org_credit_entries DROP CONSTRAINT IF EXISTS app_org_credit_entries_kind_check; ALTER TABLE app_org_credit_entries ADD CONSTRAINT app_org_credit_entries_kind_check CHECK (kind IN ('credit','charge','compute','session')); END IF; END $$;
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS app TEXT NOT NULL DEFAULT '';
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS allocation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS gpu_ms BIGINT NOT NULL DEFAULT 0 CHECK (gpu_ms >= 0);
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS price_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS app_org_credit_entries_compute ON app_org_credit_entries (org_id, app, created_at) WHERE kind = 'compute';
