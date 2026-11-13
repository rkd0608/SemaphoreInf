CREATE INDEX IF NOT EXISTS app_usage_tenant_end_session_idx ON app_usage (tenant_id, ended_at, session_id);
