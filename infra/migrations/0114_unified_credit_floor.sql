-- Plan 39 R4 (ADR-151 §11.7, decided): one accrual mechanism and one overdraft policy per
-- organization for realtime sessions and GPU compute. A paying organization may go to its floor,
-- −max($25, 15 minutes of its total burn across sessions and compute); a strict one never below
-- zero. This replaces B8's separate 15-minute grace (migration 0107).
--
-- 0107's compute_low_warned_at, compute_grace_started_at and compute_suspended_at are no longer
-- read or written. They are not dropped here: every boot re-applies 0107, which would add them
-- back, so dropping them belongs in an edit of 0107 itself.
--
-- credit_low_warned_at: the one low-credit warning (balance under 5 minutes of total burn),
-- re-armed when the balance recovers or credit is added.
ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS credit_low_warned_at TIMESTAMPTZ;

-- This month's spend (Model API, compute and session charges) kept on the account row and
-- updated with each charge, so the policy never sums the month's ledger under the row lock.
-- month_start is the UTC month the counter belongs to; a charge in a new month restarts it.
-- Backfilled once, when the columns are added.
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'app_org_credit_accounts' AND column_name = 'month_spent_micros') THEN ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS month_spent_micros BIGINT NOT NULL DEFAULT 0, ADD COLUMN IF NOT EXISTS month_start DATE NOT NULL DEFAULT date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC')::date; UPDATE app_org_credit_accounts a SET month_spent_micros = m.spent FROM (SELECT org_id, sum(amount_micros) AS spent FROM app_org_credit_entries WHERE kind IN ('charge','compute','session') AND created_at >= date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' GROUP BY org_id) m WHERE a.org_id = m.org_id; END IF; END $$;

-- Free-credit burn ceiling (Plan 39 §9a): free credit spent by strict organizations across the
-- platform, per UTC day. When a day passes the operator's ceiling, new playground sessions of
-- strict organizations are refused until the next day and one alert event is written.
CREATE TABLE IF NOT EXISTS app_billing_settings (
    singleton                       BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    -- Placeholder $100 a day: 5% of the $2,000 monthly catalog loss cap, until R7 prices.
    free_credit_daily_ceiling_micros BIGINT NOT NULL DEFAULT 100000000 CHECK (free_credit_daily_ceiling_micros >= 0),
    updated_at                      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
INSERT INTO app_billing_settings (singleton) VALUES (TRUE) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS app_free_credit_days (
    day          DATE PRIMARY KEY,
    spent_micros BIGINT NOT NULL DEFAULT 0 CHECK (spent_micros >= 0),
    tripped_at   TIMESTAMPTZ
);

-- Test mode (Plan 39 §9a): sessions on test keys run against a fake ledger that never touches
-- real balances or ledger entries. A test organization's fake account sets its regime and
-- balance; a clock offset lets SDK and CI tests advance time deterministically.
CREATE TABLE IF NOT EXISTS app_test_ledger_accounts (
    org_id           TEXT PRIMARY KEY REFERENCES app_organizations(org_id) ON DELETE CASCADE,
    regime           TEXT NOT NULL DEFAULT 'strict' CHECK (regime IN ('paying','strict')),
    balance_micros   BIGINT NOT NULL DEFAULT 5000000,
    held_micros      BIGINT NOT NULL DEFAULT 0 CHECK (held_micros >= 0),
    clock_offset_ms  BIGINT NOT NULL DEFAULT 0 CHECK (clock_offset_ms >= 0),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE IF NOT EXISTS app_test_ledger_sessions (
    session_id              TEXT PRIMARY KEY REFERENCES app_sessions(session_id) ON DELETE CASCADE,
    org_id                  TEXT NOT NULL REFERENCES app_test_ledger_accounts(org_id) ON DELETE CASCADE,
    price_micros_per_minute BIGINT NOT NULL CHECK (price_micros_per_minute > 0 AND price_micros_per_minute <= 1000000000),
    max_spend_micros        BIGINT NOT NULL DEFAULT 0 CHECK (max_spend_micros >= 0),
    hold_micros             BIGINT NOT NULL DEFAULT 0 CHECK (hold_micros >= 0),
    charged_micros          BIGINT NOT NULL DEFAULT 0 CHECK (charged_micros >= 0),
    charged_seconds         BIGINT NOT NULL DEFAULT 0 CHECK (charged_seconds >= 0),
    billable_from           TIMESTAMPTZ,
    -- The account's clock offset when the session started: advancing the clock ages only
    -- sessions already running.
    offset_at_start_ms      BIGINT NOT NULL DEFAULT 0,
    settled_at              TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS app_test_ledger_sessions_live ON app_test_ledger_sessions (org_id) WHERE settled_at IS NULL;
