-- The first attachment keeps the legacy relay ID. Each replacement gets a
-- fresh ID, so revoking one attachment can never affect its successor.
ALTER TABLE app_webrtc_attachments ADD COLUMN IF NOT EXISTS relay_id TEXT;
