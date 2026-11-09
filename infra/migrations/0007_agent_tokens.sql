-- ADR-060: one token per agent ID; only its SHA-256 is stored.
CREATE TABLE IF NOT EXISTS app_agent_tokens (
    token_hash  TEXT PRIMARY KEY,
    agent_id    TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at  TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS app_agent_tokens_agent_idx ON app_agent_tokens (agent_id);
