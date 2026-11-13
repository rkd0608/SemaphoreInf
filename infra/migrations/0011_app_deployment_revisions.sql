-- ADR-064: organization deployment history is independent of the serving registry.
CREATE TABLE IF NOT EXISTS app_org_revisions (
    revision_id     TEXT PRIMARY KEY,
    org_id          TEXT NOT NULL,
    app             TEXT NOT NULL,
    spec            JSONB NOT NULL,
    spec_sha256     TEXT NOT NULL,
    secret_versions TEXT[] NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, app, revision_id),
    FOREIGN KEY (org_id, app) REFERENCES app_registry(tenant_id, app)
);

CREATE TABLE IF NOT EXISTS app_org_revision_state (
    org_id              TEXT NOT NULL,
    app                 TEXT NOT NULL,
    active_revision_id  TEXT NOT NULL,
    desired_revision_id TEXT NOT NULL,
    PRIMARY KEY (org_id, app),
    FOREIGN KEY (org_id, app, active_revision_id) REFERENCES app_org_revisions(org_id, app, revision_id),
    FOREIGN KEY (org_id, app, desired_revision_id) REFERENCES app_org_revisions(org_id, app, revision_id)
);

CREATE TABLE IF NOT EXISTS app_org_deployment_operations (
    operation_id    TEXT PRIMARY KEY,
    org_id          TEXT NOT NULL,
    app             TEXT NOT NULL,
    revision_id     TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    state           TEXT NOT NULL CHECK (state IN ('staged','cancelled','superseded')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, idempotency_key),
    FOREIGN KEY (org_id, app, revision_id) REFERENCES app_org_revisions(org_id, app, revision_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS app_org_single_staged_deployment
ON app_org_deployment_operations (org_id, app) WHERE state='staged';

CREATE INDEX IF NOT EXISTS app_org_deployments_recent
ON app_org_deployment_operations (org_id, app, created_at DESC, operation_id DESC);

-- Recover the organization-managed Gate A baseline without changing a serving app.
INSERT INTO app_org_revisions (revision_id, org_id, app, spec, spec_sha256, secret_versions, created_at)
SELECT 'rev_' || encode(sha256(convert_to(r.tenant_id || '/' || r.app, 'UTF8')), 'hex'),
       r.tenant_id, r.app, r.spec, r.spec_sha256,
       ARRAY(SELECT b.version_id FROM app_org_secret_bindings b
             WHERE b.org_id=r.tenant_id AND b.app=r.app ORDER BY b.version_id),
       r.updated_at
FROM app_registry r JOIN app_organizations o ON o.org_id=r.tenant_id
WHERE NOT EXISTS (SELECT 1 FROM app_org_revision_state s WHERE s.org_id=r.tenant_id AND s.app=r.app)
ON CONFLICT DO NOTHING;

INSERT INTO app_org_revision_state (org_id, app, active_revision_id, desired_revision_id)
SELECT r.tenant_id,r.app,v.revision_id,v.revision_id
FROM app_registry r
JOIN app_org_revisions v ON v.org_id=r.tenant_id AND v.app=r.app
 AND v.revision_id='rev_' || encode(sha256(convert_to(r.tenant_id || '/' || r.app, 'UTF8')), 'hex')
ON CONFLICT DO NOTHING;
