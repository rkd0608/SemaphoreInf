-- Plan 39 R6 (ADR-152 §5): licence classes proposed by the intake from dated evidence, for an
-- operator to confirm or reject. A confirmation that the release's class column can hold is
-- applied to the release through the same recorded review as PATCH .../releases/{id}; the
-- classes migration 0110 cannot hold yet (commercial_conditions, needs_agreement) are recorded
-- as confirmed and applied once R4's licence records (0115) widen the column.

CREATE TABLE IF NOT EXISTS catalog_licence_proposals (
    proposal_id     TEXT PRIMARY KEY CHECK (proposal_id ~ '^lp_[a-z0-9]{8,64}$'),
    release_id      TEXT NOT NULL REFERENCES catalog_releases(release_id),
    proposed_class  TEXT NOT NULL CHECK (proposed_class IN
                        ('commercial','commercial_conditions','needs_agreement','non_commercial','needs_review')),
    family          TEXT NOT NULL DEFAULT '' CHECK (family = '' OR family ~ '^[a-z0-9][a-z0-9.-]{0,62}$'),
    -- Element lengths are bounded by the store (64 characters per family, 2000 per line).
    families        TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(families) <= 10),
    reasons         TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(reasons) <= 50),
    conflicts       TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(conflicts) <= 50),
    -- The licence record's content (ADR-152 §5): card tag, text source pinned with its hash,
    -- base models, narrowing wording, problems. Its hash excludes the collection time.
    evidence        JSONB NOT NULL CHECK (jsonb_typeof(evidence) = 'object' AND octet_length(evidence::text) <= 65536),
    evidence_sha256 TEXT NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    collected_at    TIMESTAMPTZ NOT NULL,
    proposed_by     TEXT NOT NULL CHECK (proposed_by <> '' AND length(proposed_by) <= 100),
    proposed_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    state           TEXT NOT NULL DEFAULT 'proposed' CHECK (state IN ('proposed','confirmed','rejected','superseded')),
    -- The class the operator confirmed (may differ from the proposal, e.g. after reviewing a
    -- needs_review conflict), who and why.
    decided_class   TEXT CHECK (decided_class IN
                        ('commercial','commercial_conditions','needs_agreement','non_commercial','needs_review')),
    decided_by      TEXT NOT NULL DEFAULT '' CHECK (length(decided_by) <= 100),
    decided_at      TIMESTAMPTZ,
    decision_reason TEXT NOT NULL DEFAULT '' CHECK (length(decision_reason) <= 2000),
    -- Whether the decided class was written to catalog_releases.licence_class.
    applied         BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK ((state IN ('confirmed','rejected')) = (decided_at IS NOT NULL)),
    CHECK (decided_at IS NULL OR (decided_by <> '' AND decision_reason <> '')),
    CHECK ((state = 'confirmed') = (decided_class IS NOT NULL)),
    CHECK (NOT applied OR state = 'confirmed')
);

-- The same evidence proposes once per release, unless it was superseded and has come back.
CREATE UNIQUE INDEX IF NOT EXISTS catalog_licence_proposals_evidence_idx
    ON catalog_licence_proposals (release_id, evidence_sha256) WHERE state <> 'superseded';

-- One open proposal per release: a new one supersedes the old.
CREATE UNIQUE INDEX IF NOT EXISTS catalog_licence_proposals_open_idx
    ON catalog_licence_proposals (release_id) WHERE state = 'proposed';
CREATE INDEX IF NOT EXISTS catalog_licence_proposals_release_idx
    ON catalog_licence_proposals (release_id, proposed_at DESC);

-- Decided proposals are frozen, except that a confirmed, unapplied one may be marked applied
-- with nothing else changed; evidence never changes.
CREATE OR REPLACE FUNCTION catalog_licence_proposals_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'catalog_licence_proposals rows are never deleted' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.state <> 'proposed' AND NOT (OLD.state = 'confirmed' AND NOT OLD.applied AND NEW.applied
            AND to_jsonb(NEW) - 'applied' = to_jsonb(OLD) - 'applied') THEN
        RAISE EXCEPTION 'a % licence proposal is frozen', OLD.state USING ERRCODE = 'check_violation';
    END IF;
    IF (NEW.proposal_id, NEW.release_id, NEW.proposed_class, NEW.evidence, NEW.evidence_sha256, NEW.proposed_by, NEW.proposed_at)
        IS DISTINCT FROM (OLD.proposal_id, OLD.release_id, OLD.proposed_class, OLD.evidence, OLD.evidence_sha256, OLD.proposed_by, OLD.proposed_at) THEN
        RAISE EXCEPTION 'a licence proposal''s evidence is immutable' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;

DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_licence_proposals_guard'
                   AND tgrelid = 'catalog_licence_proposals'::regclass) THEN
        CREATE TRIGGER catalog_licence_proposals_guard BEFORE UPDATE OR DELETE ON catalog_licence_proposals
            FOR EACH ROW EXECUTE FUNCTION catalog_licence_proposals_guard();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'catalog_licence_proposals_no_truncate'
                   AND tgrelid = 'catalog_licence_proposals'::regclass) THEN
        CREATE TRIGGER catalog_licence_proposals_no_truncate BEFORE TRUNCATE ON catalog_licence_proposals
            FOR EACH STATEMENT EXECUTE FUNCTION catalog_intake_no_truncate();
    END IF;
END $$;
