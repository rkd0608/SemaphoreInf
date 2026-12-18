-- Plan 39 R5b: the console's billing read asks per payer for the first API session and this
-- month's per-model minutes (appdir.RealtimeBillingStatus). Without this index both scan every
-- session the payer ever had. Re-run on every boot.
CREATE INDEX IF NOT EXISTS app_session_billing_payer_admitted ON app_session_billing (payer_org_id, admitted_at);
