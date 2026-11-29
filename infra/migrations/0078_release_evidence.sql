-- Structured release evidence belongs to the exact recycle generation.
ALTER TABLE app_replica_timeline ADD COLUMN IF NOT EXISTS release_evidence JSONB;
ALTER TABLE app_replica_timeline DROP CONSTRAINT IF EXISTS app_replica_timeline_kind_check;
ALTER TABLE app_replica_timeline ADD CONSTRAINT app_replica_timeline_kind_check
    CHECK (kind IN ('state','phase','gateway_path','session','release'));
CREATE UNIQUE INDEX IF NOT EXISTS app_replica_timeline_release_once
    ON app_replica_timeline (replica_id, agent_epoch, generation) WHERE kind='release';
