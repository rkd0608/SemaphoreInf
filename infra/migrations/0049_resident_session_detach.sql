-- The logical session keeps its slot and usage clock while an acknowledged attachment
-- is detached. A NULL attachment epoch identifies the existing black-box path.
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS attachment_epoch BIGINT;
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS resident_expires_at TIMESTAMPTZ;
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS detached_until TIMESTAMPTZ;
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS resume_hash TEXT;
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS reattach_until TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS app_sessions_detached_idx ON app_sessions (detached_until)
    WHERE state='connected' AND detached_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS app_sessions_reattach_idx ON app_sessions (gateway_id, gateway_epoch, reattach_until)
    WHERE state='connected' AND reattach_until IS NOT NULL;
