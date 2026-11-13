ALTER TABLE app_org_revision_state ADD COLUMN IF NOT EXISTS admission_mode TEXT NOT NULL DEFAULT 'open'
    CHECK (admission_mode IN ('open','paused','suspended'));

-- A retiring local replica has released every session but still owns its worker slot.
ALTER TABLE app_replicas DROP CONSTRAINT IF EXISTS app_replicas_state_check;
ALTER TABLE app_replicas ADD CONSTRAINT app_replicas_state_check
    CHECK (state IN ('starting','ready','draining','recycling','failed','lost','removed','retiring'));
