-- CORE-05a/05d: reservations and expected children are recorded with the intent, before create.
-- reservation is canonical JSON of the units the allocation holds against capacity and cost.
-- expected_children lists the owned child kinds the provider creates with the resource (for
-- example network-interface,volume); a release is confirmed only once none of them remains.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS reservation TEXT NOT NULL DEFAULT '';
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS expected_children TEXT NOT NULL DEFAULT '';

-- The intent identity, now including reservation and expected children, is immutable once written.
-- The migrator ends a statement at a line ending in a semicolon, so the function is one line.
CREATE OR REPLACE FUNCTION app_allocation_intent_immutable() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF (OLD.request_sha256 <> '' AND NEW.request_sha256 IS DISTINCT FROM OLD.request_sha256) OR (OLD.provider_token <> '' AND NEW.provider_token IS DISTINCT FROM OLD.provider_token) OR (OLD.profile_id <> '' AND NEW.profile_id IS DISTINCT FROM OLD.profile_id) OR (OLD.placement <> '' AND NEW.placement IS DISTINCT FROM OLD.placement) OR (OLD.reservation <> '' AND NEW.reservation IS DISTINCT FROM OLD.reservation) OR (OLD.expected_children <> '' AND NEW.expected_children IS DISTINCT FROM OLD.expected_children) THEN RAISE EXCEPTION 'allocation intent identity is immutable' USING ERRCODE = 'check_violation'; END IF; RETURN NEW; END; $$;
