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
                   AND table_name = 'catalog_models' AND column_name = 'loss_swept_at') THEN
        ALTER TABLE catalog_models
            ADD COLUMN IF NOT EXISTS start_on_request_period TEXT CHECK (start_on_request_period ~ '^[0-9]{4}-[0-9]{2}$'),
            ADD COLUMN IF NOT EXISTS warm_pilot BOOLEAN NOT NULL DEFAULT FALSE,
            ADD COLUMN IF NOT EXISTS playground_only BOOLEAN NOT NULL DEFAULT FALSE,
            ADD COLUMN IF NOT EXISTS playground_only_reason TEXT NOT NULL DEFAULT '',
            -- The end of the next 30-day cost review window; NULL until the first preview serves.
            ADD COLUMN IF NOT EXISTS cost_review_due TIMESTAMPTZ,
            -- The last sweep's unrecovered cost for loss_period, so a start request can be
            -- checked against the cap between sweeps.
            ADD COLUMN IF NOT EXISTS loss_micros BIGINT NOT NULL DEFAULT 0 CHECK (loss_micros >= 0),
            ADD COLUMN IF NOT EXISTS loss_period TEXT CHECK (loss_period ~ '^[0-9]{4}-[0-9]{2}$'),
            ADD COLUMN IF NOT EXISTS loss_swept_at TIMESTAMPTZ;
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

-- Every request to start a cold catalog model (Plan 39 §9a), as the gateway reports it. A
-- request is charged its estimated warm-up cost against the loss cap until the next sweep reads
-- the real GPU cost from cost attribution, so a burst of playground starts cannot pass the cap
-- between sweeps. Refused requests are kept too: they are the cap working.
CREATE TABLE IF NOT EXISTS catalog_start_requests (
    request_id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    model_id              TEXT NOT NULL REFERENCES catalog_models(model_id),
    revision_id           DATE NOT NULL,
    org_id                TEXT NOT NULL CHECK (org_id <> ''),
    user_id               TEXT NOT NULL DEFAULT '' CHECK (length(user_id) <= 200),
    purpose               TEXT NOT NULL CHECK (purpose IN ('api','playground')),
    -- strict: a free-credit-only payer, held to one start per user (across orgs) per UTC day.
    strict                BOOLEAN NOT NULL DEFAULT FALSE,
    requested_at          TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    estimated_cost_micros BIGINT NOT NULL CHECK (estimated_cost_micros >= 0),
    admitted              BOOLEAN NOT NULL,
    -- joined: admitted onto a start of the same revision still warming up; charged nothing and
    -- uses no daily start.
    joined                BOOLEAN NOT NULL DEFAULT FALSE CHECK (NOT joined OR (admitted AND estimated_cost_micros = 0)),
    refusal               TEXT NOT NULL DEFAULT '' CHECK (admitted = (refusal = '')),
    FOREIGN KEY (model_id, revision_id) REFERENCES catalog_revisions(model_id, revision_id)
);
CREATE INDEX IF NOT EXISTS catalog_start_requests_recent ON catalog_start_requests (requested_at) WHERE admitted;
CREATE INDEX IF NOT EXISTS catalog_start_requests_model ON catalog_start_requests (model_id, revision_id, requested_at);
CREATE INDEX IF NOT EXISTS catalog_start_requests_daily ON catalog_start_requests (user_id, org_id, requested_at) WHERE admitted;
