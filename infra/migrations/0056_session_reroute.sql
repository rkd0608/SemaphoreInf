-- ADR-093: a failed upstream dial marks the replica generation suspect, so no gateway admits
-- to it until a gateway path probe passes again (ingress replicas) or the mark ages out.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS suspect_at TIMESTAMPTZ;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS suspect_reason TEXT;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS suspect_generation BIGINT;
CREATE INDEX IF NOT EXISTS app_replicas_suspect ON app_replicas (suspect_at) WHERE suspect_at IS NOT NULL;

-- A never-connected session moves to another replica at most once; this records the first.
ALTER TABLE app_sessions ADD COLUMN IF NOT EXISTS rerouted_from TEXT;
