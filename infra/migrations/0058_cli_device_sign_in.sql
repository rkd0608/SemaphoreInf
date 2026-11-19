-- ADR-098: the CLI signs in through the console with a short code (OAuth device flow).
CREATE TABLE IF NOT EXISTS app_cli_device_logins (
    device_hash   TEXT PRIMARY KEY,
    user_code     TEXT NOT NULL UNIQUE,
    client_scope  TEXT NOT NULL,
    label         TEXT CHECK (label IS NULL OR label ~ '^[A-Za-z0-9 ._/-]{1,64}$'),
    requested_at  TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at    TIMESTAMPTZ NOT NULL,
    last_poll_at  TIMESTAMPTZ,
    decision      TEXT CHECK (decision IN ('approved', 'denied')),
    decided_at    TIMESTAMPTZ,
    subject       TEXT REFERENCES app_local_identities(subject),
    consumed_at   TIMESTAMPTZ,
    CHECK ((decision = 'approved') = (subject IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS app_cli_device_login_expiry ON app_cli_device_logins (expires_at);

-- Browser sign-in returns to the console page that asked for it (a same-origin path).
ALTER TABLE app_oidc_logins ADD COLUMN IF NOT EXISTS return_path TEXT NOT NULL DEFAULT '';
