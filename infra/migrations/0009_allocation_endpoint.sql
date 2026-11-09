-- ADR-062 follow-up for S4.5: a provider-assigned replica address (for example a tunnel URL)
-- that the allocated agent cannot discover from inside its own container.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS endpoint TEXT NOT NULL DEFAULT '';
