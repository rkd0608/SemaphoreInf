-- Plan 39 R4, ADR-152 §5 as amended 2026-12-17 ("adopt the four licence classes"): classes are
-- decided from dated licence records, not from the presence of a Hugging Face LICENSE file;
-- licence families are reviewed once and applied as templates; agreements are recorded.
-- Idempotent: applied on every host start.

-- The two new classes, on the release, the model and the revision. Replaced only while the
-- old three-class definition is in place, so a restart takes no table lock.
DO $$
DECLARE
    t TEXT;
BEGIN
    FOREACH t IN ARRAY ARRAY['catalog_releases','catalog_models','catalog_revisions'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_constraint
                       WHERE conrelid = t::regclass AND conname = t || '_licence_class_check'
                         AND pg_get_constraintdef(oid) LIKE '%commercial_conditions%') THEN
            EXECUTE format('ALTER TABLE %I DROP CONSTRAINT IF EXISTS %I', t, t || '_licence_class_check');
            EXECUTE format($c$ALTER TABLE %I ADD CONSTRAINT %I CHECK (licence_class IN
                ('commercial','commercial_conditions','needs_agreement','needs_review','non_commercial'))$c$,
                t, t || '_licence_class_check');
        END IF;
    END LOOP;
END $$;

-- needs_agreement, like needs_review, opens in the playground only with a recorded reason.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_models'::regclass
                   AND conname = 'catalog_models_agreement_playground_reason') THEN
        ALTER TABLE catalog_models ADD CONSTRAINT catalog_models_agreement_playground_reason
            CHECK (NOT playground_allowed OR playground_reason <> '' OR licence_class IS DISTINCT FROM 'needs_agreement');
    END IF;
END $$;

-- A licence family (CC-BY-4.0, the NVIDIA Open Model License, ...) is reviewed once by the user
-- and its conditions kept as a template: attribution text, restrictions passed into the
-- customer terms, caps. Editable while a draft; frozen once approved.
CREATE TABLE IF NOT EXISTS catalog_licence_families (
    family_id        TEXT PRIMARY KEY CHECK (family_id ~ '^[a-z0-9][a-z0-9.-]{0,63}$'),
    display_name     TEXT NOT NULL CHECK (display_name <> '' AND length(display_name) <= 120),
    -- The licence ids (lower-case) the template covers.
    licence_ids      TEXT[] NOT NULL CHECK (cardinality(licence_ids) BETWEEN 1 AND 20),
    attribution_text TEXT NOT NULL DEFAULT '' CHECK (length(attribution_text) <= 2000),
    restrictions     TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(restrictions) <= 50),
    caps             TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(caps) <= 20),
    created_by       TEXT NOT NULL CHECK (created_by <> ''),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    approved_by      TEXT NOT NULL DEFAULT '',
    approved_at      TIMESTAMPTZ,
    -- the approval was made with the user's licence approval token (SEMA_LICENCE_APPROVAL_TOKEN)
    approved_with_token BOOLEAN NOT NULL DEFAULT FALSE,
    approval_note    TEXT NOT NULL DEFAULT '' CHECK (length(approval_note) <= 2000),
    CHECK ((approved_at IS NULL) = (approved_by = '')),
    CHECK (approved_at IS NULL OR attribution_text <> ''),
    CHECK (approved_at IS NULL OR approved_with_token)
);

CREATE OR REPLACE FUNCTION catalog_licence_family_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'catalog licence families are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.approved_at IS NOT NULL THEN
        RAISE EXCEPTION 'licence family % is approved and frozen', OLD.family_id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_licence_family_guard'
                   AND tgrelid = 'catalog_licence_families'::regclass) THEN
        CREATE TRIGGER catalog_licence_family_guard BEFORE UPDATE OR DELETE ON catalog_licence_families
            FOR EACH ROW EXECUTE FUNCTION catalog_licence_family_guard();
    END IF;
END $$;

-- The two families the starting positions name, as drafts awaiting the user's review. Their
-- conditions are left for the review to write.
INSERT INTO catalog_licence_families (family_id, display_name, licence_ids, created_by) VALUES
    ('nvidia-open-model-license', 'NVIDIA Open Model License', ARRAY['nvidia-open-model-license'], 'migration 0115'),
    ('cc-by-4.0', 'Creative Commons Attribution 4.0', ARRAY['cc-by-4.0'], 'migration 0115')
ON CONFLICT (family_id) DO NOTHING;

-- The family a release is under (applied, or pending its review), and a starting position's
-- reason for opening the release's models in the playground meanwhile. Guarded so a restart
-- takes no table lock.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                   WHERE table_name = 'catalog_releases' AND column_name = 'licence_family_id'
                     AND table_schema = current_schema()) THEN
        ALTER TABLE catalog_releases ADD COLUMN IF NOT EXISTS licence_family_id TEXT REFERENCES catalog_licence_families(family_id);
        ALTER TABLE catalog_releases ADD COLUMN IF NOT EXISTS licence_playground_reason TEXT NOT NULL DEFAULT ''
            CHECK (length(licence_playground_reason) <= 500);
        ALTER TABLE catalog_releases ADD CONSTRAINT catalog_releases_conditions_family
            CHECK (licence_class <> 'commercial_conditions' OR licence_family_id IS NOT NULL);
        CREATE INDEX IF NOT EXISTS catalog_releases_family ON catalog_releases (licence_family_id) WHERE licence_family_id IS NOT NULL;
    END IF;
END $$;

-- commercial_conditions only under an approved family: its template is what the model page and
-- the customer terms show.
CREATE OR REPLACE FUNCTION catalog_release_conditions_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.licence_class = 'commercial_conditions' AND NOT EXISTS (
        SELECT 1 FROM catalog_licence_families f WHERE f.family_id = NEW.licence_family_id AND f.approved_at IS NOT NULL) THEN
        RAISE EXCEPTION 'release %: commercial_conditions needs an approved licence family', NEW.release_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_release_conditions_guard'
                   AND tgrelid = 'catalog_releases'::regclass) THEN
        CREATE TRIGGER catalog_release_conditions_guard BEFORE INSERT OR UPDATE OF licence_class, licence_family_id
            ON catalog_releases FOR EACH ROW EXECUTE FUNCTION catalog_release_conditions_guard();
    END IF;
END $$;

-- Every class decision writes a dated licence record (append-only): the declared tag, the
-- licence text's official source, the base model and its licence, narrowing card wording, any
-- conflicts found, and who decided and when. A proposed record (R6 intake) changes nothing until
-- an operator confirms it (a decided record resolving it) or rejects it (a rejected record).
CREATE TABLE IF NOT EXISTS catalog_licence_records (
    record_id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    release_id         TEXT NOT NULL REFERENCES catalog_releases(release_id),
    status             TEXT NOT NULL CHECK (status IN ('decided','proposed','rejected')),
    resolves_record_id BIGINT REFERENCES catalog_licence_records(record_id),
    declared_tag       TEXT NOT NULL CHECK (declared_tag <> '' AND length(declared_tag) <= 100),
    source_kind        TEXT NOT NULL DEFAULT '' CHECK (source_kind IN ('','hf_file','github','lab_page','semafore')),
    source_url         TEXT NOT NULL DEFAULT '' CHECK (length(source_url) <= 500),
    -- A commit or revision of the source; a GitHub source is pinned to a full commit SHA.
    pinned_ref         TEXT NOT NULL DEFAULT '' CHECK (length(pinned_ref) <= 200),
    source_sha256      TEXT NOT NULL DEFAULT '' CHECK (source_sha256 = '' OR source_sha256 ~ '^[0-9a-f]{64}$'),
    -- The licence the source's text is.
    source_licence     TEXT NOT NULL DEFAULT '' CHECK (length(source_licence) <= 100),
    base_model         TEXT NOT NULL DEFAULT '' CHECK (length(base_model) <= 200),
    base_licence       TEXT NOT NULL DEFAULT '' CHECK (length(base_licence) <= 100),
    narrowing          TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(narrowing) <= 20),
    family_id          TEXT REFERENCES catalog_licence_families(family_id),
    licence_class      TEXT NOT NULL CHECK (licence_class IN
                           ('commercial','commercial_conditions','needs_agreement','needs_review','non_commercial')),
    conflicts          TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(conflicts) <= 50),
    decided_by         TEXT NOT NULL CHECK (decided_by <> '' AND length(decided_by) <= 200),
    decided_at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    note               TEXT NOT NULL DEFAULT '' CHECK (length(note) <= 4000),
    -- written by this migration's backfill only; the application never sets it
    backfilled         BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (source_kind <> 'github' OR pinned_ref ~ '^[0-9a-f]{40}$'),
    -- An API class cites the licence text it was decided from (the 0115 backfill excepted:
    -- it copies decisions made before records existed).
    CHECK (licence_class NOT IN ('commercial','commercial_conditions') OR (source_kind <> '' AND source_licence <> '')
           OR backfilled),
    CHECK (NOT backfilled OR (status = 'decided' AND resolves_record_id IS NULL)),
    CHECK (licence_class <> 'commercial_conditions' OR family_id IS NOT NULL),
    CHECK ((status = 'rejected') <= (resolves_record_id IS NOT NULL)),
    CHECK (status <> 'proposed' OR resolves_record_id IS NULL)
);
CREATE INDEX IF NOT EXISTS catalog_licence_records_release ON catalog_licence_records (release_id, record_id);
-- A proposal is confirmed or rejected once.
CREATE UNIQUE INDEX IF NOT EXISTS catalog_licence_records_resolves ON catalog_licence_records (resolves_record_id)
    WHERE resolves_record_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS catalog_licence_records_proposed ON catalog_licence_records (record_id) WHERE status = 'proposed';
-- One backfill record per release, even when two hosts start together.
CREATE UNIQUE INDEX IF NOT EXISTS catalog_licence_records_backfill ON catalog_licence_records (release_id) WHERE backfilled;

-- A record resolves a proposal of its own release, and only a proposal.
CREATE OR REPLACE FUNCTION catalog_licence_resolves_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.resolves_record_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM catalog_licence_records p
        WHERE p.record_id = NEW.resolves_record_id AND p.status = 'proposed' AND p.release_id = NEW.release_id) THEN
        RAISE EXCEPTION 'licence record % is not a proposal of release %', NEW.resolves_record_id, NEW.release_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_licence_resolves_guard'
                   AND tgrelid = 'catalog_licence_records'::regclass) THEN
        CREATE TRIGGER catalog_licence_resolves_guard BEFORE INSERT ON catalog_licence_records
            FOR EACH ROW EXECUTE FUNCTION catalog_licence_resolves_guard();
    END IF;
END $$;

-- One record per release recorded before 0115, copying its class and what intake knew.
-- decided_by is who decided then: the reviewer, else intake. Partner sources carry no source
-- kind (their licence text was not read from Hugging Face).
INSERT INTO catalog_licence_records (release_id, status, declared_tag, source_kind, source_url, source_licence,
    licence_class, family_id, decided_by, decided_at, note, backfilled)
SELECT l.release_id, 'decided', lower(l.licence_id),
       CASE WHEN l.licence_file_id = '' THEN '' WHEN l.source = 'semafore' THEN 'semafore'
            WHEN l.source = 'huggingface' THEN 'hf_file' ELSE '' END,
       CASE WHEN l.licence_file_id = '' OR l.source NOT IN ('semafore','huggingface') THEN '' ELSE l.licence_url END,
       CASE WHEN l.source IN ('semafore','huggingface') THEN lower(l.licence_file_id) ELSE '' END,
       l.licence_class, l.licence_family_id, COALESCE(NULLIF(l.licence_reviewed_by, ''), l.intake_by),
       COALESCE(l.licence_reviewed_at, l.intake_at),
       left('backfill (migration 0115): the class decided before licence records existed'
            || CASE WHEN l.licence_review_note <> '' THEN '; review: ' || l.licence_review_note ELSE '' END, 4000),
       TRUE
FROM catalog_releases l
WHERE NOT EXISTS (SELECT 1 FROM catalog_licence_records r WHERE r.release_id = l.release_id)
ON CONFLICT DO NOTHING;

-- A signed agreement with the licensor: a hosting agreement opens needs_agreement; a
-- commercial grant reclassifies a non_commercial release (append-only).
CREATE TABLE IF NOT EXISTS catalog_licence_agreements (
    agreement_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    release_id   TEXT NOT NULL REFERENCES catalog_releases(release_id),
    kind         TEXT NOT NULL CHECK (kind IN ('hosting','commercial_grant')),
    counterparty TEXT NOT NULL CHECK (counterparty <> '' AND length(counterparty) <= 200),
    signed_on    DATE NOT NULL,
    scope        TEXT NOT NULL CHECK (scope <> '' AND length(scope) <= 1000),
    document_ref TEXT NOT NULL CHECK (document_ref <> '' AND length(document_ref) <= 500),
    recorded_by  TEXT NOT NULL CHECK (recorded_by <> '' AND length(recorded_by) <= 200),
    recorded_at  TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    -- recorded with the user's licence approval token (SEMA_LICENCE_APPROVAL_TOKEN)
    approved_with_token BOOLEAN NOT NULL CHECK (approved_with_token)
);
CREATE INDEX IF NOT EXISTS catalog_licence_agreements_release ON catalog_licence_agreements (release_id);

CREATE OR REPLACE FUNCTION catalog_licence_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = 'check_violation';
END $$;

-- Nor are they truncated (families included).
DO $$
DECLARE t TEXT;
BEGIN
    FOREACH t IN ARRAY ARRAY['catalog_licence_records','catalog_licence_agreements','catalog_licence_families'] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = t || '_no_truncate' AND tgrelid = t::regclass) THEN
            EXECUTE format('CREATE TRIGGER %I BEFORE TRUNCATE ON %I FOR EACH STATEMENT EXECUTE FUNCTION catalog_licence_append_only()',
                           t || '_no_truncate', t);
        END IF;
    END LOOP;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_licence_records_append_only'
                   AND tgrelid = 'catalog_licence_records'::regclass) THEN
        CREATE TRIGGER catalog_licence_records_append_only BEFORE UPDATE OR DELETE ON catalog_licence_records
            FOR EACH ROW EXECUTE FUNCTION catalog_licence_append_only();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_licence_agreements_append_only'
                   AND tgrelid = 'catalog_licence_agreements'::regclass) THEN
        CREATE TRIGGER catalog_licence_agreements_append_only BEFORE UPDATE OR DELETE ON catalog_licence_agreements
            FOR EACH ROW EXECUTE FUNCTION catalog_licence_append_only();
    END IF;
END $$;

-- Whether a revision of this release and class opens to the API (modelapi.APIOpen). Either kind
-- of agreement opens needs_agreement: a hosting agreement is the signed permission to host, and
-- a commercial grant moved a non_commercial release to needs_agreement in the first place. The
-- agreement's scope is text for people; it is not machine-checked.
-- The class a revision carries must be its release's (where commercial_conditions is guarded by
-- an approved family); a revision whose class disagrees stays closed.
CREATE OR REPLACE FUNCTION catalog_licence_api_open(p_release TEXT, p_class TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM catalog_releases l WHERE l.release_id = p_release AND l.licence_class = p_class)
       AND (p_class IN ('commercial','commercial_conditions')
            OR (p_class = 'needs_agreement'
                AND EXISTS (SELECT 1 FROM catalog_licence_agreements a
                            WHERE a.release_id = p_release AND a.kind IN ('hosting','commercial_grant'))))
$$;
