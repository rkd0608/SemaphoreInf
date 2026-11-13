ALTER TABLE app_org_session_limits ALTER COLUMN max_held DROP NOT NULL;
ALTER TABLE app_org_session_limits ADD COLUMN IF NOT EXISTS max_duration_s INTEGER
    CHECK (max_duration_s BETWEEN 1 AND 86400);
