-- An organization end request survives gateway changes and leaves the session's
-- capacity and usage held until the existing settlement path closes it.
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS end_requested_at TIMESTAMPTZ;
