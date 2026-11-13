ALTER TABLE app_org_invites ADD COLUMN IF NOT EXISTS cancelled_at TIMESTAMPTZ;
ALTER TABLE app_org_invites ADD COLUMN IF NOT EXISTS replaced_by TEXT REFERENCES app_org_invites(invite_id);
CREATE INDEX IF NOT EXISTS app_org_invites_listing ON app_org_invites (org_id, invite_id);
