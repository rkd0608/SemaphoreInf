ALTER TABLE app_build_sources ADD COLUMN IF NOT EXISTS verified_upload_id text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS app_build_source_uploads (
    upload_id text PRIMARY KEY,
    org_id text NOT NULL REFERENCES app_organizations(org_id),
    operation_id text NOT NULL REFERENCES app_build_sources(operation_id),
    archive_sha256 text NOT NULL,
    archive_bytes bigint NOT NULL CHECK (archive_bytes>0 AND archive_bytes<=285212672),
    token_hash text NOT NULL,
    expires_at timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','uploading','verified','failed')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    cleaned_at timestamptz
);
CREATE INDEX IF NOT EXISTS app_build_source_uploads_operation
    ON app_build_source_uploads(operation_id,created_at DESC);
