-- ADR-057: durable black-box app directory. The database clock is the only time authority.
-- Members are gateway/agent processes. Each join increments epoch, which fences older incarnations.
CREATE TABLE IF NOT EXISTS app_members (
    member_id   TEXT PRIMARY KEY,
    kind        TEXT NOT NULL CHECK (kind IN ('agent','gateway')),
    epoch       BIGINT NOT NULL CHECK (epoch > 0),
    address     TEXT NOT NULL,
    renewed_at  TIMESTAMPTZ NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL
);

-- A replica row belongs to exactly one agent epoch. held <= capacity is enforced by the engine.
CREATE TABLE IF NOT EXISTS app_replicas (
    replica_id   TEXT PRIMARY KEY,
    app          TEXT NOT NULL,
    spec_sha256  TEXT NOT NULL,
    agent_id     TEXT NOT NULL REFERENCES app_members(member_id),
    agent_epoch  BIGINT NOT NULL,
    endpoint     TEXT NOT NULL,
    capacity     INTEGER NOT NULL CHECK (capacity > 0),
    held         INTEGER NOT NULL DEFAULT 0 CHECK (held >= 0 AND held <= capacity),
    generation   BIGINT NOT NULL DEFAULT 1 CHECK (generation > 0),
    restart_after_session BOOLEAN NOT NULL,
    state        TEXT NOT NULL CHECK (state IN ('starting','ready','draining','recycling','failed','lost','removed')),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS app_replicas_admit_idx ON app_replicas (app, spec_sha256, state);

-- A session is pinned to one replica generation and owned by one gateway epoch.
CREATE TABLE IF NOT EXISTS app_sessions (
    session_id     TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    app            TEXT NOT NULL,
    replica_id     TEXT NOT NULL REFERENCES app_replicas(replica_id),
    generation     BIGINT NOT NULL,
    gateway_id     TEXT NOT NULL REFERENCES app_members(member_id),
    gateway_epoch  BIGINT NOT NULL,
    state          TEXT NOT NULL CHECK (state IN ('admitted','connected','ended')),
    admitted_at    TIMESTAMPTZ NOT NULL,
    started_at     TIMESTAMPTZ,
    ended_at       TIMESTAMPTZ,
    end_reason     TEXT
);
CREATE INDEX IF NOT EXISTS app_sessions_open_idx ON app_sessions (state) WHERE state <> 'ended';

-- Older gateways may have dialed without recording it. Only new admissions can assert false.
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS upstream_touched BOOLEAN NOT NULL DEFAULT TRUE;

-- Exactly-once usage: the primary key is the session. Rows are only ever inserted.
CREATE TABLE IF NOT EXISTS app_usage (
    session_id      TEXT PRIMARY KEY REFERENCES app_sessions(session_id),
    tenant_id       TEXT NOT NULL,
    app             TEXT NOT NULL,
    replica_id      TEXT NOT NULL,
    started_at      TIMESTAMPTZ NOT NULL,
    ended_at        TIMESTAMPTZ NOT NULL CHECK (ended_at >= started_at),
    session_minutes DOUBLE PRECISION NOT NULL CHECK (session_minutes >= 0),
    reason          TEXT NOT NULL
);
