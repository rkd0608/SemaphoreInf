-- Plan 39 R4 (ADR-152 §2-§5, §8): the model catalog moves from a JSON file into PostgreSQL.
-- A release record is what a lab published; a model is what customers address (owner/name);
-- a revision is one immutable serving build (weights + engine build) served by its own app in
-- the Semafore org; the alias is the model's floating pointer to one revision.
-- Nothing reads these tables unless the API host runs with SEMA_MODEL_CATALOG_DB=1.

-- The Semafore org that owns every catalog app. While it is unset, app names are not reserved.
CREATE TABLE IF NOT EXISTS catalog_settings (
    singleton  BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    owner_org  TEXT REFERENCES app_organizations(org_id),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS catalog_releases (
    release_id          TEXT PRIMARY KEY CHECK (release_id ~ '^rel_[a-z0-9]{8,64}$'),
    -- semafore: our own code with no weights (the CPU test models); revision is a git commit.
    source              TEXT NOT NULL CHECK (source IN ('huggingface','partner','semafore')),
    repo                TEXT NOT NULL CHECK (repo <> '' AND length(repo) <= 200),
    revision            TEXT NOT NULL CHECK (revision <> '' AND length(revision) <= 200),
    -- The licence as declared (SPDX id or the HF tag) and as read from the repo's licence file;
    -- only a matching pair of the four permissive ids is commercial without review.
    licence_id          TEXT NOT NULL CHECK (licence_id <> '' AND length(licence_id) <= 100),
    licence_file_id     TEXT NOT NULL DEFAULT '' CHECK (length(licence_file_id) <= 100),
    licence_url         TEXT NOT NULL DEFAULT '' CHECK (length(licence_url) <= 500),
    licence_class       TEXT NOT NULL CHECK (licence_class IN ('commercial','non_commercial','needs_review')),
    licence_reviewed_by TEXT NOT NULL DEFAULT '',
    licence_reviewed_at TIMESTAMPTZ,
    licence_review_note TEXT NOT NULL DEFAULT '',
    gated               BOOLEAN NOT NULL DEFAULT FALSE,
    modality            TEXT NOT NULL CHECK (modality IN ('speech','speech_to_speech','speech_recognition','world_model')),
    size_bytes          BIGINT CHECK (size_bytes >= 0),
    parameters          BIGINT CHECK (parameters >= 0),
    likes               BIGINT CHECK (likes >= 0),
    downloads_30d       BIGINT CHECK (downloads_30d >= 0),
    popularity_at       TIMESTAMPTZ,
    intake_by           TEXT NOT NULL CHECK (intake_by <> ''),
    intake_at           TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    state               TEXT NOT NULL DEFAULT 'new' CHECK (state IN ('new','packaging','rejected','published')),
    notes               TEXT NOT NULL DEFAULT '' CHECK (length(notes) <= 4000),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    -- ADR-122 pinning: a Hugging Face release is one full commit SHA.
    CHECK (source NOT IN ('huggingface','semafore') OR revision ~ '^[0-9a-f]{40}$'),
    -- Commercial from review records who reviewed it.
    CHECK (licence_reviewed_at IS NULL OR licence_reviewed_by <> ''),
    UNIQUE (source, repo, revision)
);

-- model_id is owner/name for catalog models; a legacy Model APIs id (no '/') is a seeded TTS
-- entry whose whole JSON is kept in legacy and served unchanged on /v1/audio/speech.
CREATE TABLE IF NOT EXISTS catalog_models (
    model_id           TEXT PRIMARY KEY CHECK (
                           model_id ~ '^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9][a-z0-9.-]{0,63}$'
                           OR model_id ~ '^[a-z0-9][a-z0-9.-]{0,63}$'),
    display_name       TEXT NOT NULL CHECK (display_name <> '' AND length(display_name) <= 80),
    tagline            TEXT NOT NULL DEFAULT '' CHECK (length(tagline) <= 200),
    provider           TEXT NOT NULL DEFAULT '' CHECK (length(provider) <= 80),
    category           TEXT NOT NULL CHECK (category IN ('speech','speech_to_speech','speech_recognition','world_model')),
    status             TEXT NOT NULL DEFAULT 'coming_soon' CHECK (status IN ('live','coming_soon')),
    -- Of the alias's revision; NULL until the alias points somewhere.
    serving_tier       TEXT CHECK (serving_tier IN ('preview','tuned')),
    -- The strictest class among the model's serving and deprecated revisions (ADR-152 §4.2).
    licence_class      TEXT CHECK (licence_class IN ('commercial','non_commercial','needs_review')),
    alias_revision     DATE,
    playground_allowed BOOLEAN NOT NULL DEFAULT FALSE,
    playground_reason  TEXT NOT NULL DEFAULT '' CHECK (length(playground_reason) <= 500),
    withdraws_at       TIMESTAMPTZ,
    legacy             JSONB,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    -- A test model (Plan 39 §9a) runs on CPU fakes: free, never priced, opened by test keys.
    test_mode          BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK ((legacy IS NULL) = (position('/' in model_id) > 0)),
    CHECK (NOT test_mode OR licence_class IS DISTINCT FROM 'non_commercial'),
    CHECK (legacy IS NULL OR (alias_revision IS NULL AND serving_tier IS NULL)),
    -- needs_review may open in the playground only with a recorded reason (ADR-152 §5).
    CHECK (NOT playground_allowed OR playground_reason <> '' OR licence_class IS DISTINCT FROM 'needs_review')
);

CREATE TABLE IF NOT EXISTS catalog_revisions (
    model_id                 TEXT NOT NULL REFERENCES catalog_models(model_id),
    revision_id              DATE NOT NULL,
    release_id               TEXT NOT NULL REFERENCES catalog_releases(release_id),
    weights_repo             TEXT NOT NULL CHECK (weights_repo <> ''),
    weights_commit           TEXT NOT NULL CHECK (weights_commit <> ''),
    weights_digest           TEXT NOT NULL DEFAULT '' CHECK (weights_digest = '' OR weights_digest ~ '^sha256:[0-9a-f]{64}$'),
    engine_name              TEXT NOT NULL CHECK (engine_name ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    engine_version           TEXT NOT NULL CHECK (engine_version <> '' AND length(engine_version) <= 100),
    engine_image_digest      TEXT NOT NULL CHECK (engine_image_digest ~ '^sha256:[0-9a-f]{64}$'),
    protocol_version         TEXT NOT NULL CHECK (protocol_version ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    app                      TEXT NOT NULL UNIQUE CHECK (app ~ '^catalog-[a-z0-9]([a-z0-9-]{0,52}[a-z0-9])?$'),
    serving_tier             TEXT NOT NULL CHECK (serving_tier IN ('preview','tuned')),
    licence_class            TEXT NOT NULL CHECK (licence_class IN ('commercial','non_commercial','needs_review')),
    capabilities             JSONB NOT NULL CHECK (jsonb_typeof(capabilities) = 'object'),
    conformance_path         TEXT NOT NULL DEFAULT '',
    conformance_sha256       TEXT NOT NULL DEFAULT '' CHECK (conformance_sha256 = '' OR conformance_sha256 ~ '^[0-9a-f]{64}$'),
    conformance              JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(conformance) = 'array'),
    conformance_passed       BOOLEAN NOT NULL DEFAULT FALSE,
    benchmark_path           TEXT NOT NULL DEFAULT '',
    benchmark_sha256         TEXT NOT NULL DEFAULT '' CHECK (benchmark_sha256 = '' OR benchmark_sha256 ~ '^[0-9a-f]{64}$'),
    benchmark                JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(benchmark) = 'object'),
    -- Capacity at the SLO, from benchmark: the price rule's inputs (ADR-152 §6.2).
    -- The console renders a model's controls from this schema (R2 publishes its shape).
    control_schema           JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(control_schema) = 'object'),
    -- Recorded sample conversations [{url, label, duration_s}]; added after publication too.
    samples                  JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(samples) = 'array'),
    gpu_type                 TEXT NOT NULL DEFAULT '',
    gpus_per_replica         INTEGER CHECK (gpus_per_replica BETWEEN 1 AND 8),
    sessions_per_replica     INTEGER CHECK (sessions_per_replica BETWEEN 1 AND 10000),
    state                    TEXT NOT NULL DEFAULT 'candidate' CHECK (state IN ('candidate','serving','deprecated','retired')),
    published_at             TIMESTAMPTZ,
    deprecated_at            TIMESTAMPTZ,
    retires_at               TIMESTAMPTZ,
    replacement              DATE,
    created_by               TEXT NOT NULL CHECK (created_by <> ''),
    created_at               TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (model_id, revision_id),
    FOREIGN KEY (model_id, replacement) REFERENCES catalog_revisions(model_id, revision_id),
    CHECK (state = 'candidate' OR published_at IS NOT NULL),
    CHECK (state NOT IN ('deprecated','retired') OR (deprecated_at IS NOT NULL AND retires_at IS NOT NULL)),
    CHECK (replacement IS NULL OR replacement <> revision_id),
    CHECK (state = 'candidate' OR conformance_passed)
);
CREATE INDEX IF NOT EXISTS catalog_revisions_release ON catalog_revisions (release_id);
CREATE INDEX IF NOT EXISTS catalog_revisions_retiring ON catalog_revisions (retires_at) WHERE state = 'deprecated';

-- The alias may only name one of the model's own revisions.
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'catalog_models_alias_fk'
                   AND conrelid = 'catalog_models'::regclass) THEN
        ALTER TABLE catalog_models ADD CONSTRAINT catalog_models_alias_fk
            FOREIGN KEY (model_id, alias_revision) REFERENCES catalog_revisions(model_id, revision_id);
    END IF;
END $$;

-- A revision is immutable once it leaves candidate, except its state, lifecycle dates, recorded
-- samples and a licence class change; the price rule's capacity inputs and evidence never change after.
-- States move only candidate -> serving -> deprecated -> retired; a retired row is frozen and
-- the alias's own revision must stay serving. Published revisions are never deleted.
CREATE OR REPLACE FUNCTION catalog_revision_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.state <> 'candidate' THEN
            RAISE EXCEPTION 'catalog revision %@% was published and is never deleted', OLD.model_id, OLD.revision_id
                USING ERRCODE = 'check_violation';
        END IF;
        RETURN OLD;
    END IF;
    IF OLD.state = 'retired' AND ROW(NEW.*) IS DISTINCT FROM ROW(OLD.*) THEN
        RAISE EXCEPTION 'catalog revision %@% is retired', OLD.model_id, OLD.revision_id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.state <> OLD.state AND (OLD.state, NEW.state) NOT IN
        (('candidate','serving'), ('serving','deprecated'), ('deprecated','retired')) THEN
        RAISE EXCEPTION 'catalog revision %@% cannot move from % to %', OLD.model_id, OLD.revision_id, OLD.state, NEW.state
            USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.state <> 'candidate' AND (
        NEW.model_id, NEW.revision_id, NEW.release_id, NEW.weights_repo, NEW.weights_commit, NEW.weights_digest,
        NEW.engine_name, NEW.engine_version, NEW.engine_image_digest, NEW.protocol_version, NEW.app,
        NEW.serving_tier, NEW.capabilities, NEW.control_schema, NEW.conformance_path, NEW.conformance_sha256, NEW.conformance,
        NEW.conformance_passed, NEW.benchmark_path, NEW.benchmark_sha256, NEW.benchmark, NEW.gpu_type,
        NEW.gpus_per_replica, NEW.sessions_per_replica, NEW.published_at, NEW.created_by, NEW.created_at
    ) IS DISTINCT FROM (
        OLD.model_id, OLD.revision_id, OLD.release_id, OLD.weights_repo, OLD.weights_commit, OLD.weights_digest,
        OLD.engine_name, OLD.engine_version, OLD.engine_image_digest, OLD.protocol_version, OLD.app,
        OLD.serving_tier, OLD.capabilities, OLD.control_schema, OLD.conformance_path, OLD.conformance_sha256, OLD.conformance,
        OLD.conformance_passed, OLD.benchmark_path, OLD.benchmark_sha256, OLD.benchmark, OLD.gpu_type,
        OLD.gpus_per_replica, OLD.sessions_per_replica, OLD.published_at, OLD.created_by, OLD.created_at
    ) THEN
        RAISE EXCEPTION 'catalog revision %@% is immutable once published', OLD.model_id, OLD.revision_id
            USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.state <> 'serving' AND EXISTS (SELECT 1 FROM catalog_models m
            WHERE m.model_id = NEW.model_id AND m.alias_revision = NEW.revision_id) THEN
        RAISE EXCEPTION 'catalog revision %@% is the alias and must stay serving', NEW.model_id, NEW.revision_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

-- The alias may only point at a serving revision.
CREATE OR REPLACE FUNCTION catalog_alias_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.alias_revision IS NOT NULL AND NEW.alias_revision IS DISTINCT FROM OLD.alias_revision AND NOT EXISTS (
            SELECT 1 FROM catalog_revisions r
            WHERE r.model_id = NEW.model_id AND r.revision_id = NEW.alias_revision AND r.state = 'serving') THEN
        RAISE EXCEPTION 'the alias of % may only point at a serving revision', NEW.model_id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

-- Append-only: the model page shows when and why the alias moved.
CREATE TABLE IF NOT EXISTS catalog_alias_history (
    move_id       BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    model_id      TEXT NOT NULL REFERENCES catalog_models(model_id),
    from_revision DATE,
    to_revision   DATE NOT NULL,
    moved_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    moved_by      TEXT NOT NULL CHECK (moved_by <> ''),
    reason        TEXT NOT NULL CHECK (reason <> '' AND length(reason) <= 1000),
    FOREIGN KEY (model_id, to_revision) REFERENCES catalog_revisions(model_id, revision_id)
);
CREATE INDEX IF NOT EXISTS catalog_alias_history_model ON catalog_alias_history (model_id, moved_at DESC);

-- Every operator change to the catalog, append-only.
CREATE TABLE IF NOT EXISTS catalog_audit (
    audit_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    actor    TEXT NOT NULL CHECK (actor <> ''),
    action   TEXT NOT NULL CHECK (action <> ''),
    target   TEXT NOT NULL,
    detail   JSONB NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS catalog_audit_target ON catalog_audit (target, at DESC);

CREATE OR REPLACE FUNCTION catalog_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = 'check_violation';
END $$;
-- Triggers are created once, never dropped and re-created, so a host restart leaves no window
-- without the guards and takes no ACCESS EXCLUSIVE lock on a table being read.
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_revision_guard' AND tgrelid = 'catalog_revisions'::regclass) THEN
        CREATE TRIGGER catalog_revision_guard BEFORE UPDATE OR DELETE ON catalog_revisions
        FOR EACH ROW EXECUTE FUNCTION catalog_revision_guard();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_alias_guard' AND tgrelid = 'catalog_models'::regclass) THEN
        CREATE TRIGGER catalog_alias_guard BEFORE UPDATE OF alias_revision ON catalog_models
        FOR EACH ROW EXECUTE FUNCTION catalog_alias_guard();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_alias_history_append_only' AND tgrelid = 'catalog_alias_history'::regclass) THEN
        CREATE TRIGGER catalog_alias_history_append_only BEFORE UPDATE OR DELETE ON catalog_alias_history
        FOR EACH ROW EXECUTE FUNCTION catalog_append_only();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_audit_append_only' AND tgrelid = 'catalog_audit'::regclass) THEN
        CREATE TRIGGER catalog_audit_append_only BEFORE UPDATE OR DELETE ON catalog_audit
        FOR EACH ROW EXECUTE FUNCTION catalog_append_only();
    END IF;
END $$;
