-- P22-A2: record that a provider create was issued, and its operation handle, on the
-- allocation row. The reconciler must never judge a row absent while its create operation
-- is unresolved: providers whose read surface cannot observe an in-flight resource (Nebius
-- hides it until the create operation completes, ~104s for one L40S) otherwise look
-- authoritatively absent, and the release path deletes the VM and aborts its own create
-- (R7 retry7, docs/verification/r7-retry7-aborted-create-20261124.md). Backfill stays
-- empty: rows that predate the handle keep the created_at-age judgment.
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS create_issued_at timestamptz;
ALTER TABLE app_allocations ADD COLUMN IF NOT EXISTS create_operation text NOT NULL DEFAULT '';
