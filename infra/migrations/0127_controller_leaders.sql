-- Hardening E13: one active controller per scope when two run (one per zone). The standby takes
-- the lease only after it lapsed by the member outage grace; the active controller's member
-- epoch fences any stale incarnation on takeover.
CREATE TABLE IF NOT EXISTS app_controller_leaders (
  scope text PRIMARY KEY CHECK (scope <> ''),
  holder text NOT NULL CHECK (holder <> ''),
  renewed_at timestamptz NOT NULL,
  expires_at timestamptz NOT NULL
);
