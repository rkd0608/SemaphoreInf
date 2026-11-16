ALTER TABLE app_org_session_limits ADD COLUMN IF NOT EXISTS max_queued INTEGER
    CHECK (max_queued > 0);
