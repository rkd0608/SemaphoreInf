-- P22-B4 (ADR-112): retired revisions' placement copies are deleted by the fleet controller. A
-- row is marked first, so no worker starts on a copy that is being deleted and a new copy waits
-- until the row is gone; the row is removed only after the placement objects and image are.
ALTER TABLE app_placement_artifacts ADD COLUMN IF NOT EXISTS deleting_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS app_placement_artifacts_placement_idx ON app_placement_artifacts (placement, copied_at);
