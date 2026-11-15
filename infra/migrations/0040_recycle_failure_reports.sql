-- OPS-03 (ADR-067): a failed recycle keeps its report, like a failed start: the last recycle
-- step reached, a fixed reason and a bounded, redacted output tail.
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_recycle_failed_at TIMESTAMPTZ;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_recycle_failed_phase TEXT;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_recycle_reason TEXT;
ALTER TABLE app_replicas ADD COLUMN IF NOT EXISTS org_recycle_tail TEXT;
