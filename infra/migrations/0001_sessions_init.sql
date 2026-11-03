-- SemaphoreInf durable schema (ADR-005: Postgres is the ONLY authority)
-- Matches plan 02 §9 exactly. CI runs migrations up/down on an ephemeral DB before merge.

CREATE TABLE IF NOT EXISTS sessions (
    id                 TEXT PRIMARY KEY,                     -- minted at create; never reused
    tenant_id          TEXT NOT NULL,
    model_revision     TEXT NOT NULL,
    slo_profile        TEXT NOT NULL,
    memory_policy      TEXT NOT NULL,
    price_list_version INTEGER NOT NULL,                     -- grandfather pricing (F21/ADR-010)
    status             TEXT NOT NULL CHECK (status IN
                         ('CREATED','RESERVED','ACTIVE','PAUSED','RECOVERING',
                          'DRAINING','CLOSED','LOST','REJECTED','EXPIRED')),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Append-only ownership ledger: CAS = INSERT with the next lease_epoch, PK enforces I1/I2.
CREATE TABLE IF NOT EXISTS session_epochs (
    session_id    TEXT NOT NULL REFERENCES sessions(id),
    lease_epoch   BIGINT  NOT NULL CHECK (lease_epoch > 0),
    owner_agent   TEXT    NOT NULL,
    owner_runner  TEXT    NOT NULL,
    reason        TEXT    NOT NULL,
    leased_at     TIMESTAMPTZ NOT NULL,
    expires_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (session_id, lease_epoch)
);

-- Reason-coded transition audit (state machine of plan 02 §6; source for replay).
CREATE TABLE IF NOT EXISTS session_events (
    session_id TEXT NOT NULL REFERENCES sessions(id),
    ts         TIMESTAMPTZ NOT NULL DEFAULT now(),
    kind       TEXT NOT NULL,
    reason     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS session_events_session_ts_idx ON session_events (session_id, ts DESC);

-- ADR-010: append-only, epoch-fenced metering. Idempotent fold key guarantees replay-safe
-- billing; ticks whose lease_epoch does not match the session's current epoch are filtered
-- at ingest AND counted (stale_epoch_elected), never merged (CH-18/I1 defense in depth).
CREATE TABLE IF NOT EXISTS metering_ticks (
    session_id  TEXT NOT NULL REFERENCES sessions(id),
    lease_epoch BIGINT NOT NULL,
    kind        TEXT NOT NULL,
    seq_start   BIGINT NOT NULL,
    seq_end     BIGINT NOT NULL,
    value       DOUBLE PRECISION NOT NULL,
    ts_ms       BIGINT NOT NULL,
    gateway_id  TEXT NOT NULL,
    PRIMARY KEY (session_id, gateway_id, kind, seq_start, seq_end)
);
CREATE INDEX IF NOT EXISTS metering_ticks_session_idx ON metering_ticks (session_id);
