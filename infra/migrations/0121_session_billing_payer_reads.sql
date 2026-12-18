-- Plan 39 R5b: the console's billing read asks per payer for the first API session and this
-- month's per-model minutes (appdir.RealtimeBillingStatus). Without this index both scan every
-- session the payer ever had. Re-run on every boot: the catalog check keeps re-runs from taking
-- the table's SHARE lock (CREATE INDEX IF NOT EXISTS takes it before it finds the index), and the
-- lock timeout keeps a first build from stalling admission and settlement behind a long writer.
DO $$
BEGIN
    IF to_regclass('app_session_billing_payer_admitted') IS NULL THEN
        SET LOCAL lock_timeout = '5s';
        CREATE INDEX IF NOT EXISTS app_session_billing_payer_admitted ON app_session_billing (payer_org_id, admitted_at);
    END IF;
END $$;
