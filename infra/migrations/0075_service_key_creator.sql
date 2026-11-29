-- Short-lived "try app" session keys (Plan 26 J5, user decision 2026-11-29). An owner, admin or
-- developer may mint a 5-minute session key for one app (what `sema-app connect` and the
-- console test page use). created_by records the human who minted a key, so a developer can
-- revoke only the keys they minted themselves. NULL for keys created before this column.
ALTER TABLE app_org_service_keys ADD COLUMN IF NOT EXISTS created_by TEXT;
