-- Pending operator release keeps the original allocation state and its reservation.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS release_requested_at TIMESTAMPTZ;
