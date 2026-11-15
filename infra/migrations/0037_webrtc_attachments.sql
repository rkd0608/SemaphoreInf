-- CORE-03c: WebRTC admission and attachment. A grant redeemed at
-- POST /v1/apps/{app}/webrtc-sessions admits the session and stores the hash of a one-use
-- attach ticket in the same transaction. The held slot stays reserved until a live gateway
-- claims the ticket once before attach_deadline, or the hold is released (relay setup
-- failure or abandonment). After the claim the session belongs to the claiming gateway and
-- its handshake is timed from claimed_at. Usage still starts at the connected commit.
CREATE TABLE IF NOT EXISTS app_webrtc_attachments (
    session_id      TEXT PRIMARY KEY REFERENCES app_sessions(session_id),
    ticket_hash     TEXT NOT NULL UNIQUE,
    attach_deadline TIMESTAMPTZ NOT NULL,
    max_duration_s  INTEGER NOT NULL CHECK (max_duration_s > 0),
    idle_timeout_s  INTEGER NOT NULL CHECK (idle_timeout_s >= 0),
    claimed_by      TEXT REFERENCES app_members(member_id),
    claimed_epoch   BIGINT,
    claimed_at      TIMESTAMPTZ,
    CHECK ((claimed_by IS NULL) = (claimed_at IS NULL) AND (claimed_at IS NULL) = (claimed_epoch IS NULL))
);
CREATE INDEX IF NOT EXISTS app_webrtc_attachments_unclaimed_idx
    ON app_webrtc_attachments (attach_deadline) WHERE claimed_at IS NULL;

-- CORE-03d: the worker ICE address a WebRTC replica advertises (host:port, UDP). A scoped
-- media relay forwards only to this address.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS ice_address TEXT;

-- CORE-03d: relay lifecycle. relay_assigned_at is written before the relay is requested, so
-- every relay that may exist is revoked once its session ends; relay_revoked_at records the
-- confirmed closure.
ALTER TABLE app_webrtc_attachments ADD COLUMN IF NOT EXISTS relay_assigned_at TIMESTAMPTZ;
ALTER TABLE app_webrtc_attachments ADD COLUMN IF NOT EXISTS relay_revoked_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS app_webrtc_attachments_unrevoked_idx
    ON app_webrtc_attachments (session_id) WHERE relay_assigned_at IS NOT NULL AND relay_revoked_at IS NULL;
