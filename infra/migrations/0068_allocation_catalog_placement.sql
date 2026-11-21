-- P22-B4 (ADR-112): the catalog placement a fleet allocation was made on, so the API can sign a
-- worker's artifact grants from that placement's own store. Null for single-placement
-- controllers, whose workers read the platform store. Distinct from `placement`, which is the
-- provider's own location (account/region/subnet).
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS catalog_placement TEXT;
