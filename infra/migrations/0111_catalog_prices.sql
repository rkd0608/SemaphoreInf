-- Plan 39 R4 (ADR-152 §6.2-§6.3): cost-plus prices per catalog revision, in integer micro-USD
-- per connected minute. A price is immutable; a change is a new row with a later
-- effective_from. The formula's inputs are frozen on the row so a reader can recompute it:
--   cost/min  = gpu_hourly_cost_micros × gpus_per_replica ÷ (60 × sessions_per_replica × utilisation)
--   price/min = ceil(cost/min ÷ (1 − margin))
CREATE TABLE IF NOT EXISTS catalog_prices (
    price_id               TEXT PRIMARY KEY CHECK (price_id ~ '^cpr_[a-z0-9]{8,64}$'),
    model_id               TEXT NOT NULL,
    revision_id            DATE NOT NULL,
    micros_per_minute      BIGINT NOT NULL CHECK (micros_per_minute > 0 AND micros_per_minute <= 1000000000),
    effective_from         TIMESTAMPTZ NOT NULL,
    announced_at           TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    gpu_type               TEXT NOT NULL CHECK (gpu_type <> ''),
    -- The reviewed provider cost (app_gpu_prices.cost_micros_per_gpu_hour) it was computed from.
    gpu_price_id           TEXT NOT NULL REFERENCES app_gpu_prices(price_id),
    gpu_hourly_cost_micros BIGINT NOT NULL CHECK (gpu_hourly_cost_micros > 0),
    gpus_per_replica       INTEGER NOT NULL CHECK (gpus_per_replica BETWEEN 1 AND 8),
    sessions_per_replica   INTEGER NOT NULL CHECK (sessions_per_replica BETWEEN 1 AND 10000),
    utilisation            NUMERIC(5,4) NOT NULL CHECK (utilisation >= 0.05 AND utilisation <= 1),
    margin                 NUMERIC(5,4) NOT NULL CHECK (margin >= 0.40 AND margin <= 0.95),
    benchmark_ref          TEXT NOT NULL CHECK (benchmark_ref ~ '^[0-9a-f]{64}$'),
    created_by             TEXT NOT NULL CHECK (created_by <> ''),
    created_at             TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (model_id, revision_id) REFERENCES catalog_revisions(model_id, revision_id),
    UNIQUE (model_id, revision_id, effective_from),
    -- Never below the 40% floor (B8 §9): 0.6 × price × minutes of paid capacity ≥ GPU cost.
    CHECK (0.6 * micros_per_minute * 60 * sessions_per_replica * utilisation >= gpu_hourly_cost_micros::numeric * gpus_per_replica)
);
-- The UNIQUE index above serves "the price in effect at t" (model, revision, latest effective_from).
CREATE INDEX IF NOT EXISTS catalog_prices_gpu_price ON catalog_prices (gpu_price_id);

DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_prices_append_only' AND tgrelid = 'catalog_prices'::regclass) THEN
        CREATE TRIGGER catalog_prices_append_only BEFORE UPDATE OR DELETE ON catalog_prices
        FOR EACH ROW EXECUTE FUNCTION catalog_append_only();
    END IF;
END $$;
