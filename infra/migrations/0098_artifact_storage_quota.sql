-- Physical retained/staging object payload reservations. New organizations use
-- 100 GiB; organizations present at rollout must reconcile existing versions first.
CREATE TABLE IF NOT EXISTS app_artifact_storage_accounts (
 org_id TEXT PRIMARY KEY REFERENCES app_organizations(org_id),
 max_bytes BIGINT NOT NULL DEFAULT 107374182400 CHECK(max_bytes>0 AND max_bytes<=1125899906842624),
 used_bytes BIGINT NOT NULL DEFAULT 0 CHECK(used_bytes>=0),
 inventory_epoch BIGINT NOT NULL DEFAULT 0,
 inventory_ready BOOLEAN NOT NULL DEFAULT true
);
CREATE TABLE IF NOT EXISTS app_artifact_storage_objects (
 org_id TEXT NOT NULL REFERENCES app_artifact_storage_accounts(org_id),
 store_scope TEXT NOT NULL,
 object_key TEXT NOT NULL,
 bytes BIGINT NOT NULL CHECK(bytes>=0),
 write_until TIMESTAMPTZ NOT NULL,
 external_write BOOLEAN NOT NULL DEFAULT false,
 retired BOOLEAN NOT NULL DEFAULT false,
 PRIMARY KEY(org_id,store_scope,object_key)
);
CREATE TABLE IF NOT EXISTS app_artifact_storage_keys (
 org_id TEXT NOT NULL,
 store_scope TEXT NOT NULL,
 canonical_key TEXT NOT NULL,
 object_key TEXT NOT NULL,
 PRIMARY KEY(org_id,store_scope,canonical_key),
 FOREIGN KEY(org_id,store_scope,object_key) REFERENCES app_artifact_storage_objects(org_id,store_scope,object_key)
);
CREATE TABLE IF NOT EXISTS app_artifact_storage_uploads (
 org_id TEXT NOT NULL,
 store_scope TEXT NOT NULL,
 canonical_key TEXT NOT NULL,
 object_key TEXT NOT NULL,
 PRIMARY KEY(org_id,store_scope,canonical_key),
 FOREIGN KEY(org_id,store_scope,object_key) REFERENCES app_artifact_storage_objects(org_id,store_scope,object_key) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS app_artifact_storage_deletions (
 org_id TEXT NOT NULL REFERENCES app_artifact_storage_accounts(org_id),
 store_scope TEXT NOT NULL,
 prefix TEXT NOT NULL,
 operation_id TEXT NOT NULL,
 PRIMARY KEY(org_id,store_scope,prefix)
);
CREATE TABLE IF NOT EXISTS app_artifact_storage_initializations (
 name TEXT PRIMARY KEY
);
-- A single statement makes the one-time legacy fence atomic and rerunnable.
WITH initialized AS (
 INSERT INTO app_artifact_storage_initializations(name) VALUES ('physical-object-quota')
 ON CONFLICT DO NOTHING RETURNING name
)
INSERT INTO app_artifact_storage_accounts(org_id,inventory_ready)
SELECT org_id,false FROM app_organizations WHERE EXISTS(SELECT 1 FROM initialized)
ON CONFLICT DO NOTHING;
