# Staging authentication repair, 2026-11-22

R6 `s5-20261122-2030-94ab` failed during Terraform planning, before apply or any
workload. Receipt: `dist/r6-session.XEf6El/run-r6e/result.json`: status failed,
stages [], teardown.verified_empty true, teardown.errors [], teardown.listings {}.
The infrastructure method sets apply_started only after a successful plan; that
point was not reached. The failed work directory and receipt remain intact.

The original provider error was reproduced read-only and retained in
`dist/r6-session.XEf6El/terraform-credential-original.log`: "No valid credential
sources found", then EC2 IMDS fallback on this Mac. The w0-console profile uses
login_session. AWS CLI STS succeeded with that profile, but the pinned Terraform
provider did not resolve it. The launch preflight had checked the CLI, not Terraform.

A credential_process bridge to the same CLI profile makes the unchanged Terraform
plan succeed: 144 to add, 0 change, 0 destroy. Nothing was applied. The reusable
`tools/with_staging_auth.py` passed real AWS account verification, Nebius image
verification and the exact Terraform read-only plan. See
`dist/r6-session.XEf6El/terraform-credential-helper.log`.

The wrapper creates a mode-0600 config containing only a command and profile/region;
no credential values are written. SDKs obtain temporary credentials over a captured
process pipe, including expiration, from the AWS CLI's login resolver. It removes
stale inherited credential variables, pins the original config to avoid recursive
credential_process invocation, disables local IMDS fallback and execs the target so
TTY and signal-based staging cleanup remain intact. It does not modify global AWS
profiles. The credential_process contract is documented by
[AWS CLI export-credentials](https://docs.aws.amazon.com/cli/latest/reference/configure/export-credentials.html).

Five local regression tests cover exporter re-invocation, private config permissions,
no token values in config/log output, inherited stale credentials, config recursion,
profile validation/default handling, account mismatch and Nebius project validation.
Python compilation, lint and whitespace checks pass. No long-duration renewal soak
is claimed; the standard process-provider mechanism supplies expiration/refresh.

Nebius CLI read of the replacement READY image succeeds using semaphoreinf. A real
MCP initialize/list-tools plus service/help discovery and that same image lookup also
succeeded. Its earlier failures were startup configuration: incompatible Pydantic
with MCP SDK 1.16.0, and the wrong default CLI executable path. The corrected Codex
launcher keeps SAFE_MODE=true, sets NEBIUS_CLI_BIN and constrains Pydantic to >=2.11,<2.12.
This verifies operator CLI/MCP access; controller service-account operation is tested
by R6, not inferred from operator access.

The existing launcher now uses the auth wrapper and a fresh run-r6e-authfix work
folder/log, preserving the failed folder. Its immutable R6 packet remains unchanged
and validates offline. The original launcher is retained as run-r6e-before-auth-fix.sh.
A user must paste the launcher in the visible Codex terminal; no hidden retry started.

## Launcher-gate regression and correction

The first auth-wrapper launcher attempt stopped before registration or any resource
creation. Its temporary_aws_session gate re-exported credentials through the bridge,
and AWS CLI's process-profile cycle detector rejected w0-console -> w0-console.
Changing AWS_CONFIG_FILE inside the exporter had been enough for STS and Terraform
but did not distinguish the profiles for CLI export's recursion guard. The launcher
chain had not been tested through that final runner gate before handing it to the user.

The bridge now uses a distinct sema-login-bridge-w0-console profile whose process
exports from the original w0-console login. Source profiles remain unchanged. The
wrapper itself verifies that CLI export returns complete temporary credentials before
STS, so this failure is caught at preflight. No tokens are printed or persisted.

Actual launcher-chain verification used the same shell, Auth0 environment/Keychain
loader, wrapper, frozen plan, owner and work arguments, pipeline and TTY. Its diagnostic
child invoked the original runner temporary_aws_session function without executing
main or creating resources: export exit 0, SessionToken present true, Expiration present
true, runner gate true. Read-only Terraform planning through the corrected distinct
profile also passed. Logs: launcher-preflight.log and terraform-distinct-profile.log
under dist/r6-session.XEf6El. Previous gate failure retained as
run-r6e-auth-gate-failure.log. No live retry was launched during these checks.
