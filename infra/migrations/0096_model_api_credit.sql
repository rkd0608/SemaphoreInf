-- Model APIs (docs/plan/model-apis.md): models we tune and run, called with an organization key
-- and paid per use from prepaid credit. Amounts are integer micro-USD (ADR-108).
--
-- A request first takes a hold under the account row lock, so concurrent requests can never spend
-- the same credit twice; the hold becomes a charge only when the whole response was delivered and
-- is released, at no cost, when it was not. A hold that outlives its request (a crashed gateway)
-- expires and is released the next time the organization asks for credit.

-- Organization keys may carry the new models:invoke scope, alone or with the existing ones.
ALTER TABLE app_org_service_keys
    DROP CONSTRAINT IF EXISTS app_org_service_keys_scopes_check,
    ADD CONSTRAINT app_org_service_keys_scopes_check CHECK (cardinality(scopes) > 0 AND
        (scopes <@ ARRAY['apps:read','deploy:write','secrets:bind','logs:read','usage:read','models:invoke'] OR
         scopes IN (ARRAY['sessions:mint'], ARRAY['sessions:end']))) NOT VALID;

CREATE TABLE IF NOT EXISTS app_org_credit_accounts (
    org_id               TEXT PRIMARY KEY REFERENCES app_organizations(org_id) ON DELETE CASCADE,
    balance_micros       BIGINT NOT NULL DEFAULT 0 CHECK (balance_micros >= 0),
    held_micros          BIGINT NOT NULL DEFAULT 0 CHECK (held_micros >= 0 AND held_micros <= balance_micros),
    -- NULL means no monthly limit; spend is then limited by the balance alone.
    monthly_limit_micros BIGINT CHECK (monthly_limit_micros IS NULL OR monthly_limit_micros >= 0),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS app_org_credit_holds (
    hold_id       TEXT PRIMARY KEY,
    org_id        TEXT NOT NULL REFERENCES app_org_credit_accounts(org_id) ON DELETE CASCADE,
    model         TEXT NOT NULL,
    actor_kind    TEXT NOT NULL,
    actor_id      TEXT NOT NULL,
    actor_label   TEXT NOT NULL,
    characters    INTEGER NOT NULL CHECK (characters >= 0),
    amount_micros BIGINT NOT NULL CHECK (amount_micros >= 0),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at    TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS app_org_credit_holds_expiry ON app_org_credit_holds (org_id, expires_at);

-- Append-only: credit added, requests charged, and requests that ran but were not charged.
CREATE TABLE IF NOT EXISTS app_org_credit_entries (
    entry_id      BIGSERIAL PRIMARY KEY,
    org_id        TEXT NOT NULL REFERENCES app_org_credit_accounts(org_id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('credit','charge')),
    status        TEXT NOT NULL CHECK (status IN ('credit_added','charged','not_charged')),
    -- Idempotency for credit: one grant per payment (for example stripe:<checkout session>).
    ref           TEXT NOT NULL DEFAULT '',
    model         TEXT NOT NULL DEFAULT '',
    actor_label   TEXT NOT NULL DEFAULT '',
    characters    INTEGER NOT NULL DEFAULT 0 CHECK (characters >= 0),
    audio_ms      BIGINT NOT NULL DEFAULT 0 CHECK (audio_ms >= 0),
    amount_micros BIGINT NOT NULL CHECK (amount_micros >= 0),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX IF NOT EXISTS app_org_credit_entries_ref ON app_org_credit_entries (org_id, ref) WHERE ref <> '';
CREATE INDEX IF NOT EXISTS app_org_credit_entries_recent ON app_org_credit_entries (org_id, created_at DESC, entry_id DESC);
