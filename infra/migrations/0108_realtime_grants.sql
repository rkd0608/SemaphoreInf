-- Plan 39 R3 (ADR-151 §2, §4.3): realtime client secrets. A client secret is a session grant
-- that also names its payer, model, preset and locks. It may be minted by an org service key
-- with models:invoke or the new mint-only realtime:mint scope (no app binding), recorded in
-- issuer_key_id, or by an existing app-bound sessions:mint key, recorded in issuer_id as today.
-- Exactly one of the two is set.

-- realtime:mint stands alone, like sessions:mint: it may only mint and revoke client secrets.
-- realtime:test (Plan 39 §9a) stands alone too: a test key opens and mints only test sessions
-- on the catalog test models (CPU fakes), and no other route accepts it, so it can never spend credit.
-- Every boot re-runs every migration, so each version of this check is NOT VALID: the earlier,
-- narrower ones (0017, 0022, 0096) must not fail on keys with newer scopes, and new rows are
-- still checked against the last version applied, this one until a later migration widens it.
ALTER TABLE app_org_service_keys
    DROP CONSTRAINT IF EXISTS app_org_service_keys_scopes_check,
    ADD CONSTRAINT app_org_service_keys_scopes_check CHECK (cardinality(scopes) > 0 AND
        (scopes <@ ARRAY['apps:read','deploy:write','secrets:bind','logs:read','usage:read','models:invoke'] OR
         scopes IN (ARRAY['sessions:mint'], ARRAY['sessions:end'], ARRAY['realtime:mint'], ARRAY['realtime:test']))) NOT VALID;

ALTER TABLE app_session_grants ALTER COLUMN issuer_id DROP NOT NULL;
ALTER TABLE app_session_grants
    ADD COLUMN IF NOT EXISTS issuer_key_id TEXT REFERENCES app_org_service_keys(key_id),
    -- The caller's org, charged for a catalog session; differs from org_id (the owner).
    -- Set exactly for realtime client secrets, which only /v1/realtime redeems.
    ADD COLUMN IF NOT EXISTS payer_org_id TEXT REFERENCES app_organizations(org_id),
    ADD COLUMN IF NOT EXISTS purpose TEXT,
    ADD COLUMN IF NOT EXISTS model_ref TEXT,
    ADD COLUMN IF NOT EXISTS catalog_revision TEXT,
    ADD COLUMN IF NOT EXISTS max_spend_micros BIGINT,
    ADD COLUMN IF NOT EXISTS end_user_id TEXT,
    ADD COLUMN IF NOT EXISTS session_preset JSONB,
    ADD COLUMN IF NOT EXISTS locked TEXT[],
    ADD COLUMN IF NOT EXISTS playground_user_id TEXT,
    ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ,
    -- A test grant (minted by a realtime:test key) and its simulated outcome (Plan 39 §9a).
    ADD COLUMN IF NOT EXISTS test BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS simulate JSONB;

DO $$
BEGIN
IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname='app_session_grants_issuer_check') THEN
    ALTER TABLE app_session_grants ADD CONSTRAINT app_session_grants_issuer_check
        CHECK ((issuer_id IS NULL) <> (issuer_key_id IS NULL));
END IF;
END;
$$;

-- These two checks are dropped and re-added on every run (NOT VALID, like the scope check), so
-- a database that ran an earlier version of this migration gets the current definition.
ALTER TABLE app_session_grants
    DROP CONSTRAINT IF EXISTS app_session_grants_realtime_check,
    -- A realtime client secret carries all of its terms; an ordinary grant carries none and
    -- always has an app-bound issuer.
    ADD CONSTRAINT app_session_grants_realtime_check CHECK (
        (payer_org_id IS NULL AND purpose IS NULL AND model_ref IS NULL AND catalog_revision IS NULL
         AND max_spend_micros IS NULL AND end_user_id IS NULL AND session_preset IS NULL AND locked IS NULL
         AND playground_user_id IS NULL AND issuer_id IS NOT NULL)
        OR
        (payer_org_id IS NOT NULL AND purpose IN ('api','playground') AND model_ref IS NOT NULL
         AND length(model_ref) BETWEEN 1 AND 115
         AND (catalog_revision IS NULL OR catalog_revision ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$')
         AND (max_spend_micros IS NULL OR max_spend_micros > 0)
         AND (end_user_id IS NULL OR length(end_user_id) BETWEEN 1 AND 128)
         AND session_preset IS NOT NULL AND jsonb_typeof(session_preset)='object'
         AND locked IS NOT NULL AND (purpose='playground') = (playground_user_id IS NOT NULL)
         AND NOT (test AND purpose='playground'))) NOT VALID,
    DROP CONSTRAINT IF EXISTS app_session_grants_simulate_check,
    -- Only a test grant carries a simulated outcome; an ordinary grant is never a test.
    ADD CONSTRAINT app_session_grants_simulate_check
        CHECK ((simulate IS NULL OR test) AND (NOT test OR payer_org_id IS NOT NULL)) NOT VALID;
