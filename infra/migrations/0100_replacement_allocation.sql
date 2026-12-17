-- R20/R21: one newly admitted allocation per replacement. R06 stays separate.
ALTER TABLE app_worker_replacements ADD COLUMN IF NOT EXISTS replacement_allocation_id text REFERENCES app_allocations(allocation_id);
CREATE UNIQUE INDEX IF NOT EXISTS app_replacement_allocation_once ON app_worker_replacements(replacement_allocation_id)
 WHERE replacement_allocation_id IS NOT NULL;
