-- Preserve local subjects and membership foreign keys. Hosted identities get their own
-- internal subject and are resolved only by the verified issuer and subject pair.
ALTER TABLE app_local_identities ADD COLUMN IF NOT EXISTS oidc_issuer TEXT;
ALTER TABLE app_local_identities ADD COLUMN IF NOT EXISTS oidc_subject TEXT;
ALTER TABLE app_local_identities DROP CONSTRAINT IF EXISTS app_oidc_identity_fields,
    ADD CONSTRAINT app_oidc_identity_fields CHECK ((oidc_issuer IS NULL) = (oidc_subject IS NULL));
CREATE UNIQUE INDEX IF NOT EXISTS app_local_identity_email ON app_local_identities (email)
    WHERE oidc_issuer IS NULL;
ALTER TABLE app_local_identities DROP CONSTRAINT IF EXISTS app_local_identities_email_key;
CREATE UNIQUE INDEX IF NOT EXISTS app_oidc_identity ON app_local_identities (oidc_issuer, oidc_subject);

CREATE TABLE IF NOT EXISTS app_oidc_logins (
    state_hash   TEXT PRIMARY KEY,
    browser_hash TEXT NOT NULL,
    client_scope TEXT NOT NULL,
    verifier     TEXT NOT NULL,
    nonce        TEXT NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS app_oidc_login_expiry ON app_oidc_logins (expires_at);

CREATE TABLE IF NOT EXISTS app_hosted_human_sessions (
    token_hash TEXT PRIMARY KEY,
    subject    TEXT NOT NULL REFERENCES app_local_identities(subject),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS app_hosted_session_expiry ON app_hosted_human_sessions (expires_at);
