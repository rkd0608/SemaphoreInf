-- ADR-065: organization cache volumes. Each row is one block volume that holds one
-- organization's artifact file store and moves between that organization's workers. A volume
-- is leased to at most one allocation, never to another organization's, and returns to the
-- pool only after its worker is terminal and the provider observes it detached.
CREATE TABLE IF NOT EXISTS app_org_cache_volumes (
    volume_id     TEXT PRIMARY KEY,
    org_id        TEXT NOT NULL,
    cluster       TEXT NOT NULL,
    zone          TEXT NOT NULL,
    provider_ref  TEXT UNIQUE,
    state         TEXT NOT NULL CHECK (state IN ('available','leased','releasing','quarantined','deleting','deleted')),
    allocation_id TEXT UNIQUE REFERENCES app_allocations(allocation_id),
    leased_at     TIMESTAMPTZ,
    released_at   TIMESTAMPTZ,
    detail        TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    CHECK ((state IN ('leased','releasing')) = (allocation_id IS NOT NULL)),
    CHECK (state <> 'available' OR provider_ref IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS app_org_cache_volumes_pool ON app_org_cache_volumes (org_id, cluster, zone) WHERE state = 'available';

-- A lease must name an allocation of the same organization and cluster. Keep the function
-- body on one line for the line-delimited migration runner.
CREATE OR REPLACE FUNCTION app_org_cache_volume_same_org() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.allocation_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM app_allocations a WHERE a.allocation_id = NEW.allocation_id AND a.org_id = NEW.org_id AND a.cluster = NEW.cluster) THEN RAISE EXCEPTION 'cache volume % cannot be leased outside its organization and cluster', NEW.volume_id; END IF; RETURN NEW; END; $$;

DROP TRIGGER IF EXISTS app_org_cache_volume_same_org ON app_org_cache_volumes;
CREATE TRIGGER app_org_cache_volume_same_org BEFORE INSERT OR UPDATE ON app_org_cache_volumes
FOR EACH ROW EXECUTE FUNCTION app_org_cache_volume_same_org();
