-- Image CUDA routing (ADR-146): the CUDA a revision's image needs, read from its verified image
-- proof at stage/deploy (ADR-145), so the controller never places it on a placement whose
-- declared driver is too old (a mixed fleet during a driver rollout, or a driver rollback).
-- NULL means unknown or not needed (CPU, no CUDA in the image config, forward compatibility on):
-- such revisions are placed as before.
ALTER TABLE app_org_revisions ADD COLUMN IF NOT EXISTS image_cuda TEXT
    CHECK (image_cuda IS NULL OR image_cuda ~ '^[0-9]{1,3}\.[0-9]{1,3}$');
