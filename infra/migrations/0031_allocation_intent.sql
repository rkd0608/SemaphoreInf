-- CORE-05a: durable allocation intent and reconciliation evidence.
-- Before create, the ledger records an immutable hash of the exact create request, the token the
-- provider must use for idempotency, and the launch profile and placement every create uses.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS request_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS provider_token TEXT NOT NULL DEFAULT '';
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS profile_id TEXT NOT NULL DEFAULT '';
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS placement TEXT NOT NULL DEFAULT '';

-- The last reconciliation's observation: pending, running, stopping, stopped, terminal,
-- absent (authoritatively) or uncertain (no conclusion could be drawn).
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS observed_phase TEXT NOT NULL DEFAULT '';
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS observed_at TIMESTAMPTZ;

-- A quarantined provider resource is recorded before cleanup with a fixed reason code:
-- untracked, duplicate, wrong_profile, post_terminal or late_duplicate.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS quarantine_reason TEXT NOT NULL DEFAULT '';

-- The intent identity is immutable once written.
-- The migrator ends a statement at a line ending in a semicolon, so the function is one line.
CREATE OR REPLACE FUNCTION app_allocation_intent_immutable() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF (OLD.request_sha256 <> '' AND NEW.request_sha256 IS DISTINCT FROM OLD.request_sha256) OR (OLD.provider_token <> '' AND NEW.provider_token IS DISTINCT FROM OLD.provider_token) OR (OLD.profile_id <> '' AND NEW.profile_id IS DISTINCT FROM OLD.profile_id) OR (OLD.placement <> '' AND NEW.placement IS DISTINCT FROM OLD.placement) THEN RAISE EXCEPTION 'allocation intent identity is immutable' USING ERRCODE = 'check_violation'; END IF; RETURN NEW; END; $$;

DROP TRIGGER IF EXISTS app_allocation_intent_immutable ON app_allocations;
CREATE TRIGGER app_allocation_intent_immutable BEFORE UPDATE ON app_allocations
FOR EACH ROW EXECUTE FUNCTION app_allocation_intent_immutable();
