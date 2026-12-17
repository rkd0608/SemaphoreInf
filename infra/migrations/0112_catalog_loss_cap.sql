-- Plan 39 R4 (ADR-152 §6.4): the preview loss cap and the 30-day cost review. Unrecovered GPU
-- cost is read from cost attribution (migration 0065) minus session revenue, month to date, so
-- there is no new meter; these columns only record what the sweep decided.

-- start_on_request_period: the calendar month ('YYYY-MM', UTC) in which the model passed its
-- cap (or the all-preview cap); it keeps no warm replica until that month ends.
-- warm_pilot: an approved warm pilot, outside the cap. playground_only: the 30-day review found
-- revenue below cost; API sessions get model_playground_only until repriced or tuned.
-- Guarded, so a host restart takes no ACCESS EXCLUSIVE lock once the columns exist.
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema()
                   AND table_name = 'catalog_models' AND column_name = 'cost_review_due') THEN
        ALTER TABLE catalog_models
            ADD COLUMN IF NOT EXISTS start_on_request_period TEXT CHECK (start_on_request_period ~ '^[0-9]{4}-[0-9]{2}$'),
            ADD COLUMN IF NOT EXISTS warm_pilot BOOLEAN NOT NULL DEFAULT FALSE,
            ADD COLUMN IF NOT EXISTS playground_only BOOLEAN NOT NULL DEFAULT FALSE,
            ADD COLUMN IF NOT EXISTS playground_only_reason TEXT NOT NULL DEFAULT '',
            -- The end of the next 30-day cost review window; NULL until the first preview serves.
            ADD COLUMN IF NOT EXISTS cost_review_due TIMESTAMPTZ;
    END IF;
END $$;

-- One row per scope, month and level already alerted, so a restart or a second API host never
-- repeats an alert. scope is a model id or '*' for all previews together.
CREATE TABLE IF NOT EXISTS catalog_loss_alerts (
    scope           TEXT NOT NULL CHECK (scope <> ''),
    period          TEXT NOT NULL CHECK (period ~ '^[0-9]{4}-[0-9]{2}$'),
    level           INTEGER NOT NULL CHECK (level IN (80, 100)),
    loss_micros     BIGINT NOT NULL CHECK (loss_micros >= 0),
    cap_micros      BIGINT NOT NULL CHECK (cap_micros > 0),
    alerted_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (scope, period, level)
);
