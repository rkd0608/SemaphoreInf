-- P22-B4 (ADR-112): a prepared worker reports the image Docker actually created its container
-- from, and the control plane refuses readiness unless it is the revision's verified image (its
-- config digest or its manifest digest). Every path into ready is checked, as in 0029, and a
-- recycle clears the report so each new container must report again.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS running_image TEXT;

CREATE OR REPLACE FUNCTION app_prepared_worker_running_image() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    expected JSONB;
BEGIN
    IF NEW.state = 'recycling' AND TG_OP = 'UPDATE' AND OLD.state <> 'recycling' THEN
        NEW.running_image := NULL;
        RETURN NEW;
    END IF;
    IF NEW.state <> 'ready' OR (TG_OP = 'UPDATE' AND OLD.state = 'ready') THEN
        RETURN NEW;
    END IF;
    SELECT v.resolved_image INTO expected
    FROM app_allocations a
    JOIN app_org_revisions v ON v.revision_id = a.org_revision_id
    WHERE a.allocation_id = NEW.agent_id AND a.org_revision_id = NEW.org_revision_id;
    IF expected IS NULL THEN
        RETURN NEW; -- not a prepared worker, or a revision without a verified image
    END IF;
    IF NEW.running_image IS NOT NULL AND NEW.running_image <> '' AND (
        NEW.running_image = expected->>'config_digest'
        OR NEW.running_image = split_part(expected->>'reference', '@', 2)) THEN
        RETURN NEW;
    END IF;
    RETURN NULL;
END; $$;

DROP TRIGGER IF EXISTS app_prepared_worker_running_image ON app_replicas;
CREATE TRIGGER app_prepared_worker_running_image BEFORE INSERT OR UPDATE OF state ON app_replicas
FOR EACH ROW EXECUTE FUNCTION app_prepared_worker_running_image();
