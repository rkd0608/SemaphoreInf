-- A worker reports how far its weight download has come, so app status can show it while the
-- machine is still starting. Sizes only; nothing about the files themselves.
ALTER TABLE app_allocations
 ADD COLUMN IF NOT EXISTS weights_downloaded_bytes bigint,
 ADD COLUMN IF NOT EXISTS weights_total_bytes bigint,
 ADD COLUMN IF NOT EXISTS weights_progress_at timestamptz;
