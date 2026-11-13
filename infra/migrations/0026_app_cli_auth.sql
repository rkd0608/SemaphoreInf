ALTER TABLE app_oidc_logins
    ADD COLUMN IF NOT EXISTS cli_redirect TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cli_state TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cli_challenge TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS app_cli_login_codes (
    code_hash    TEXT PRIMARY KEY,
    client_scope TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    challenge    TEXT NOT NULL,
    subject      TEXT NOT NULL REFERENCES app_local_identities(subject),
    expires_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS app_cli_login_code_expiry ON app_cli_login_codes (expires_at);
