-- OPS-01: the usage export reports admissions that never connected as zero-minute diagnostics,
-- by their end time, alongside settled usage.
CREATE INDEX IF NOT EXISTS app_sessions_unconnected_end_idx ON app_sessions (tenant_id, ended_at, session_id)
WHERE state = 'ended' AND started_at IS NULL;
