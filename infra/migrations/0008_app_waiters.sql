-- ADR-061: durable session demand. A gateway records a waiter while a session waits for capacity.
CREATE TABLE IF NOT EXISTS app_waiters (
    waiter_id   TEXT PRIMARY KEY,
    app         TEXT NOT NULL,
    gateway_id  TEXT NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS app_waiters_app_idx ON app_waiters (app, expires_at);
