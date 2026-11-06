-- Encrypted objects are immutable. This append-only index is the visibility boundary.
-- The directory publishes under the same sessions row lock as ownership changes.
CREATE TABLE IF NOT EXISTS session_checkpoints (
    session_id TEXT NOT NULL REFERENCES sessions(id),
    state_epoch BIGINT NOT NULL CHECK (state_epoch > 0),
    source_seq BIGINT NOT NULL CHECK (source_seq >= 0),
    lease_epoch BIGINT NOT NULL CHECK (lease_epoch > 0),
    record JSONB NOT NULL,
    committed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (session_id, state_epoch)
);
