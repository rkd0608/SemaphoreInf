-- Operator-set platform-registry storage cap per organization (ADR-118 §6). An organization
-- without a row uses the platform default (100 GiB, user decision 2026-11-29).
CREATE TABLE IF NOT EXISTS app_org_registry_limits (
    org_id     TEXT PRIMARY KEY,
    max_bytes  BIGINT NOT NULL CHECK (max_bytes > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
