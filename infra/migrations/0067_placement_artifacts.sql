-- P22-B4 (ADR-112): at prepare, a revision's exact verified artifact bundle and image digest are
-- copied once per allowed placement. The row is immutable: a repeated prepare verifies it, and a
-- different digest is a new revision, never an overwrite. Workers read the copy for their own
-- placement, so no worker needs another provider's credentials.
CREATE TABLE IF NOT EXISTS app_placement_artifacts (
    revision_id     TEXT NOT NULL REFERENCES app_org_revisions(revision_id) ON DELETE CASCADE,
    placement       TEXT NOT NULL,
    provider        TEXT NOT NULL,
    artifact_sha256 TEXT NOT NULL CHECK (artifact_sha256 <> ''),
    image_digest    TEXT NOT NULL CHECK (image_digest <> ''),
    object_ref      TEXT NOT NULL CHECK (object_ref <> ''),
    copied_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (revision_id, placement)
);
