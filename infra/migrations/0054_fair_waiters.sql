-- Fair admission: waiters keep their arrival time, so a new session cannot take a freed slot
-- ahead of an older one, and record why they wait. Only capacity waits are demand for workers;
-- a session held back by a session quota would not be served sooner by another worker.
ALTER TABLE app_waiters ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp();
ALTER TABLE app_waiters ADD COLUMN IF NOT EXISTS reason TEXT NOT NULL DEFAULT 'capacity'
    CHECK (reason IN ('capacity', 'quota'));
CREATE INDEX IF NOT EXISTS app_waiters_order_idx ON app_waiters (app, created_at);
