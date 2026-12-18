-- Refused admissions as scaler demand (hardening 2026-12-17, ADR-129 §3 demand signal).
-- A refused request leaves no waiter row, so the scaler never saw it. Each gateway sums its
-- capacity refusals per app in memory and adds them here every few seconds; the score decays
-- with a half-life the writers and the scaler agree on (default 60 s), so it reads as
-- "sessions refused recently". One row per app; no row per refused request.
CREATE TABLE IF NOT EXISTS app_refusal_demand (
    org_id     TEXT NOT NULL,
    app        TEXT NOT NULL,
    score      DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (score >= 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (org_id, app)
);
