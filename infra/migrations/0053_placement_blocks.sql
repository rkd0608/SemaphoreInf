-- A revision the controller cannot place: no configured provider can serve it, or a pinned
-- secret version is unavailable. Recorded with the controller's fixed reason so app status can
-- say why no worker starts; removed once a worker is allocated for the revision.
CREATE TABLE IF NOT EXISTS app_org_placement_blocks (
    revision_id TEXT PRIMARY KEY,
    org_id      TEXT NOT NULL,
    app         TEXT NOT NULL,
    reason      TEXT NOT NULL,
    since       TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS app_org_placement_blocks_app ON app_org_placement_blocks (org_id, app);
