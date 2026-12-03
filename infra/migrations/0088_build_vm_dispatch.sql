-- The VM provider can hold this fence independently of a particular API process.
CREATE TABLE IF NOT EXISTS app_build_vm_dispatch (
    attempt_id text PRIMARY KEY REFERENCES app_build_launches(attempt_id),
    state text NOT NULL CHECK (state IN ('dispatched','fenced','rejected')),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
