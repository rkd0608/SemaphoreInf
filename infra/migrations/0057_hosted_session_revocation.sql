-- ADR-097: a person lists and revokes their hosted sessions; an operator revokes a subject's.
-- A session's device label (CLI) and when it was last renewed, at most hourly.
ALTER TABLE app_hosted_human_sessions ADD COLUMN IF NOT EXISTS label TEXT
    CHECK (label IS NULL OR label ~ '^[A-Za-z0-9 ._/-]{1,64}$');
ALTER TABLE app_hosted_human_sessions ADD COLUMN IF NOT EXISTS last_used_at TIMESTAMPTZ;
