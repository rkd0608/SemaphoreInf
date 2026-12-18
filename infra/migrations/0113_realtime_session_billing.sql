-- Plan 39 R4 (ADR-151 §11): realtime catalog sessions are charged per connected second to the
-- caller's organization (the payer) from the shared credit ledger (migrations 0096, 0107).
-- Amounts are integer micro-USD.

-- Credit regime (§11.2). An organization becomes paying with its first confirmed Stripe top-up,
-- set in the same transaction as that credit. Free-credit-only organizations stay strict.
-- The backfill runs once, when the column is added, not on every boot.
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'app_org_credit_accounts' AND column_name = 'first_paid_at') THEN ALTER TABLE app_org_credit_accounts ADD COLUMN IF NOT EXISTS first_paid_at TIMESTAMPTZ; UPDATE app_org_credit_accounts a SET first_paid_at = p.first FROM (SELECT org_id, min(created_at) AS first FROM app_org_credit_entries WHERE kind = 'credit' AND ref LIKE 'stripe:%' GROUP BY org_id) p WHERE a.org_id = p.org_id; END IF; END $$;

-- Billing state of one metered session, written at admission. The session row (app_sessions)
-- keeps the clock's end (ended_at, end_reason); this row keeps payer, frozen price, regime, the
-- strict hold and what was charged. settled_at is set once, by the final settlement.
CREATE TABLE IF NOT EXISTS app_session_billing (
    -- No cascade: deleting a session must never drop an unsettled strict hold with it.
    session_id              TEXT PRIMARY KEY REFERENCES app_sessions(session_id),
    payer_org_id            TEXT NOT NULL REFERENCES app_org_credit_accounts(org_id) ON DELETE CASCADE,
    owner_org_id            TEXT NOT NULL DEFAULT '',
    app                     TEXT NOT NULL DEFAULT '',
    -- The catalog model (owner/name) and revision (YYYY-MM-DD) the session ran: revenue per
    -- model revision for the catalog loss cap (ADR-152 §6.4).
    model                   TEXT NOT NULL DEFAULT '',
    revision                TEXT NOT NULL DEFAULT '',
    purpose                 TEXT NOT NULL DEFAULT 'api',
    playground_user_id      TEXT NOT NULL DEFAULT '',
    end_user_id             TEXT NOT NULL DEFAULT '',
    regime                  TEXT NOT NULL CHECK (regime IN ('paying','strict')),
    price_micros_per_minute BIGINT NOT NULL CHECK (price_micros_per_minute > 0 AND price_micros_per_minute <= 1000000000),
    max_spend_micros        BIGINT NOT NULL DEFAULT 0 CHECK (max_spend_micros >= 0),
    -- Strict organizations only: what is left of the admission hold. It is part of the
    -- account's held_micros, and is never released free by an expiry: only settlement ends it.
    hold_micros             BIGINT NOT NULL DEFAULT 0 CHECK (hold_micros >= 0),
    charged_micros          BIGINT NOT NULL DEFAULT 0 CHECK (charged_micros >= 0),
    charged_seconds         BIGINT NOT NULL DEFAULT 0 CHECK (charged_seconds >= 0),
    -- The settled length from the session record: daily playground minutes count it.
    connected_seconds       BIGINT NOT NULL DEFAULT 0 CHECK (connected_seconds >= 0),
    admitted_at             TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    -- The first upstream frame relayed (or the SDP answer returned): the bill starts here.
    billable_from           TIMESTAMPTZ,
    settled_at              TIMESTAMPTZ,
    CHECK (max_spend_micros = 0 OR charged_micros <= max_spend_micros)
);
-- Live metered sessions per payer: the payer-org cap and the burn read at every accrual.
CREATE INDEX IF NOT EXISTS app_session_billing_live ON app_session_billing (payer_org_id) WHERE settled_at IS NULL;
-- A playground user's sessions: the one-live-session check and today's playground minutes.
CREATE INDEX IF NOT EXISTS app_session_billing_playground ON app_session_billing (playground_user_id, admitted_at)
    WHERE playground_user_id <> '';

-- The ledger learns session charges: ref session:<id>:<cum_seconds> per accrual and
-- session:<id>:end for the settlement, idempotent through the (org_id, ref) unique index. The
-- kind CHECK that admits 'session' is kept in 0107, which every boot re-applies first.
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS seconds BIGINT NOT NULL DEFAULT 0 CHECK (seconds >= 0);
ALTER TABLE app_org_credit_entries ADD COLUMN IF NOT EXISTS revision TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS app_org_credit_entries_session_revenue ON app_org_credit_entries (model, revision, created_at)
    INCLUDE (amount_micros) WHERE kind = 'session';

-- Free credit (§11.8): $5 once per verified user, across all organizations. The fact is kept
-- apart from the ledger, with no cascade, so deleting the organization never frees it again.
CREATE TABLE IF NOT EXISTS app_signup_credits (
    user_id    TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL,
    granted_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
