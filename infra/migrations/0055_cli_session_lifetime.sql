-- CLI sessions last while they are used (ADR-092). A browser session keeps its 30-minute
-- cookie; a CLI session expires after 14 idle days and at most 90 days after sign-in.
ALTER TABLE app_hosted_human_sessions ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'browser'
    CHECK (kind IN ('browser', 'cli'));
ALTER TABLE app_hosted_human_sessions ADD COLUMN IF NOT EXISTS issued_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp();
ALTER TABLE app_hosted_human_sessions ADD COLUMN IF NOT EXISTS absolute_expires_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS app_hosted_session_subject ON app_hosted_human_sessions (subject);
