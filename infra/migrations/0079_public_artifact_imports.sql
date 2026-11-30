-- Durable pre-deployment public imports (ADR-122). Source URLs are erased at terminal state.
CREATE TABLE IF NOT EXISTS app_artifact_imports (
 job_id TEXT PRIMARY KEY,
 org_id TEXT NOT NULL REFERENCES app_organizations(org_id),
 app TEXT NOT NULL,
 app_identity TEXT NOT NULL,
 request_hash TEXT NOT NULL,
 artifact_id TEXT NOT NULL,
 request JSONB,
 state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','cancelling','succeeded','failed','cancelled')),
 reserved_bytes BIGINT NOT NULL CHECK (reserved_bytes>=0),
 attempt INTEGER NOT NULL DEFAULT 0,
 lease_hash TEXT,
 lease_until TIMESTAMPTZ,
 deadline TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()+interval '2 hours',
 downloaded_bytes BIGINT NOT NULL DEFAULT 0,
 reused_bytes BIGINT NOT NULL DEFAULT 0,
 failure_code TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX IF NOT EXISTS app_artifact_imports_idempotent
 ON app_artifact_imports(org_id,app,app_identity,request_hash)
 WHERE state IN ('queued','running','cancelling','succeeded');
CREATE INDEX IF NOT EXISTS app_artifact_imports_pending ON app_artifact_imports(created_at)
 WHERE state IN ('queued','running','cancelling');
