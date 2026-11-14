-- CORE-05d: inner cleanup evidence for dedicated workers.
-- stop_confirmed is set only when the worker itself closed the replica and confirmed it
-- (ConfirmStopped, ConfirmReaped, or its own transition to removed), never by the controller.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS stop_confirmed BOOLEAN NOT NULL DEFAULT false;

-- stale_since starts when a stale allocation first holds no session. A live worker gets a
-- grace period from then to stop and confirm its own replicas before the controller does it.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS stale_since TIMESTAMPTZ;

-- inner_cleanup is recorded once termination is confirmed: confirmed when the worker confirmed
-- stopping every replica it ran, unobserved when only the outer termination was verified.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS inner_cleanup TEXT NOT NULL DEFAULT '';
