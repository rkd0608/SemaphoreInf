# Local organization onboarding

This walkthrough covers [Gate A](../plan/16-production-backend.md#proposed-implementation-order).
Use a disposable local Postgres database and dummy credentials and secret values. The
[local identity bootstrap](../adr/0063-organization-credentials-and-secret-references.md)
trusts the operator to attest each dummy identity. Keep this API on loopback.

## Start the API

Set `SEMA_APP_DSN` to the local database, `SEMA_APP_ADMIN_TOKEN` to a test operator token
of at least 32 characters, and `SEMA_APP_LOCAL_ORG_SECRET_KEY` to a separate 32-byte hex key.
The migration command includes the organization tables. Run from the repository root.

```sh
go build -o /tmp/sema-app-local-org ./cmd/sema-app
/tmp/sema-app-local-org migrate
/tmp/sema-app-local-org api --listen 127.0.0.1:8081 --local-organizations
```

## Create a team, invite a viewer, and deploy

In another shell with the test operator token set, capture the response tokens without printing
them to the terminal. The example uses `jq` to extract fields from the API envelope.

```sh
export SEMA_API_URL=http://127.0.0.1:8081
sema_local_owner=$(/tmp/sema-app-local-org local-identity issue \
  --subject owner --email owner@example.test | jq -er .data.token)
sema_local_viewer=$(/tmp/sema-app-local-org local-identity issue \
  --subject viewer --email viewer@example.test | jq -er .data.token)
sema_local_org=$(SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org create \
  --name 'Echo pilot' | jq -er .data.id)
sema_local_invite=$(SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org invite create \
  --org "$sema_local_org" --email viewer@example.test --role viewer | jq -er .data.token)
SEMA_API_KEY="$sema_local_viewer" SEMA_INVITE_TOKEN="$sema_local_invite" \
  /tmp/sema-app-local-org invite redeem --org "$sema_local_org"

sema_local_secret=$(printf '%s' 'local-dummy-value' | SEMA_API_KEY="$sema_local_owner" \
  /tmp/sema-app-local-org org-secret create --org "$sema_local_org" --app echo --name fixture \
  | jq -er .data.id)
sema_local_key=$(SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org-key create \
  --org "$sema_local_org" --name ci --scopes deploy:write,secrets:bind,apps:read)
sema_local_ci=$(printf '%s\n' "$sema_local_key" | jq -er .data.token)
sema_local_key_id=$(printf '%s\n' "$sema_local_key" | jq -er .data.id)
SEMA_API_KEY="$sema_local_ci" /tmp/sema-app-local-org app deploy --org "$sema_local_org" \
  --spec apps/examples/echo.json --secret-versions "$sema_local_secret"
SEMA_API_KEY="$sema_local_viewer" /tmp/sema-app-local-org app status \
  --org "$sema_local_org" --name echo
SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org-key revoke \
  --org "$sema_local_org" --key "$sema_local_key_id"
SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org audit --org "$sema_local_org"
```

The scoped deploy records the validated echo spec and its app-bound reference in the registry.
The scoped status command shows the recorded config version and reference IDs. Worker readiness,
runtime secret delivery and short-lived session credentials are later gates. Scoped CI keys
authorize only the organization management routes. Existing CLI calls without `--org` keep
their legacy credential and routing behavior.

## Verification, 2026-11-11

The focused suite passed in a disposable Linux container with PostgreSQL 16, its own loopback
network, a read-only filesystem and test inputs, bounded resources, and dummy credentials.
The container was removed after the run.

- The real HTTP handlers and database accepted two organizations and one redemption from
  two concurrent submissions for the same invitation. Wrong-email and wrong-organization
  redemption were refused.
- A scoped CI key registered the CPU echo app. A viewer and the second organization could
  not deploy it. The API rejected foreign and wrong-app secret references and blocked a
  key without binding scope from replacing the secret-bearing app.
- The key was rejected after revocation and by legacy routes. Key lists, app reads and
  audit output omitted secret values. The crypto check refused modified organization, app,
  name and version identities.
- The built CLI drove local identity bootstrap, organization creation, invite redemption,
  secret version creation, key issuance, echo registration, status and revocation through the
  real loopback API. The server refused a non-loopback listener for this mode.
- Legacy deploy versioning and the existing gateway, admission, metering, recycle and fencing
  regressions passed. This run checked registration for the organization-managed echo app.

## Organization lifecycle, 2026-11-12

With the local API and identities above, the owner can rename the organization, change a member's
role, remove a member, or transfer ownership to an existing member. The original owner becomes
an admin after transfer. Admins can manage developers and viewers.

```sh
SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org rename \
  --org "$sema_local_org" --name 'Echo pilot team'
SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org member-role \
  --org "$sema_local_org" --subject viewer --role developer
SEMA_API_KEY="$sema_local_owner" /tmp/sema-app-local-org org transfer-ownership \
  --org "$sema_local_org" --subject viewer
```

Use `org member-remove --org "$sema_local_org" --subject <member>` to remove a non-owner member
within the acting member's role authority.

`TestPgOrganizationMembershipAndOwnership` passed ten race-enabled runs on PostgreSQL 17.11
with the working tree based on `52f8f0b36189`. In each run, one of two concurrent transfers from
the same owner succeeded. The other was refused after the old owner's role changed. The test
also checked scope, role escalation, removal of the current owner, immediate loss of access
after removal, and audit events for successful writes. `TestOrganizationMembershipClient`
verified the CLI's methods, paths, request bodies and bearer credentials over loopback HTTP.
The full Go race suite and vet passed. PostgreSQL shutdown was confirmed.

The follow-up [OIDC verification](local-hosted-identity.md) covers browser sign-in and pilot
eligibility. The [archive workflow](local-organization-archive.md) covers draining and confirmed
retirement.

## Invitation management, 2026-11-12

Apply the default migrations to enable invitation management on the organization API.

| Request | Behavior |
| --- | --- |
| `GET /v1/orgs/{org}/invitations` | Owners and admins can list invitation metadata, including pending, expired, redeemed, and cancelled states. Pages are ordered by invitation ID. Pass the returned `next` value as `after` to continue. |
| `DELETE /v1/orgs/{org}/invitations/{invite}` | Cancels an unredeemed invitation. Repeated cancellation succeeds without another audit entry. |
| `POST /v1/orgs/{org}/invitations/{invite}/resend` | Replaces a pending or expired invitation with a fresh ID, token, and expiry. The email and role carry over, and the old metadata identifies the replacement. |

Owners can cancel or replace admin, developer, and viewer invitations. Admins can cancel or
replace developer and viewer invitations. Resend returns the new token once for delivery by the
caller. Cancellation, replacement, and redemption serialize on the organization write lock.
List and audit responses omit both tokens and token digests.

`TestPgOrganizationInvitationLifecycle` exercised the API with PostgreSQL 17.11 on macOS at base
`52f8f0b36189` with working-tree changes. Five race-enabled runs passed. The test covered migration
of an existing invite, tenant and role boundaries, cancellation racing redemption, replacement of
live and expired invitations, audit redaction, and pagination. The full Go race suite and vet
passed. PostgreSQL shutdown was confirmed. [Integration test](../../pkg/appapi/invitations_test.go)

## Service-key rotation and audit, 2026-11-12

An owner or admin can send `POST /v1/orgs/{org}/keys/{key}/rotate` with a JSON object. Optional
`ttl_seconds` sets the successor lifetime and defaults to 24 hours. Optional `overlap_seconds`
keeps the old key usable for at most that many seconds, subject to its original expiry. Overlap
must be shorter than the successor lifetime. Omit both fields with `{}` for immediate revocation
and the default lifetime.

Rotation issues one successor with the same name, scopes and app binding. The response contains
the fresh token once and is marked `no-store`. Key lists expose the old key's `rotated_to` ID and
expiry. Retrying rotation against the same old key returns a conflict. An old session grant loses
admission authority when its issuer expires or is revoked.

Organization API responses return a server-generated `X-Request-ID`. Successful mutations and
authorized rotation conflicts carry the same `request_id` in audit along with their result.
Historical audit rows retain their event data and have no request ID. Key lists and audit omit
token values and digests.

`TestPgOrganizationServiceKeyRotation` passed five race-enabled runs on PostgreSQL 17.11 at base
`52f8f0b36189` with working-tree changes. The test verified app and scope preservation, overlap,
immediate revocation, one successor under competing requests, unspent grant refusal, and audit
correlation. The full Go race suite and vet passed, and PostgreSQL shutdown was confirmed.
[Integration test](../../pkg/appapi/service_key_rotation_test.go)

## Service-key permissions and last use, 2026-11-12

New keys can request `logs:read` for app log snapshots and `usage:read` for totals and JSON or
CSV reports. Both scopes can be bound to one app. Usage requests without an explicit app filter
then use the key's app, and a different app is refused. `apps:read` on a new key covers app and
deployment metadata. Organization archive requires an owner session.

Keys issued before the permission migration retain their `apps:read` access to logs and usage.
The key list shows `legacy_read_access` for those keys. Rotation preserves their compatibility
and keeps the exact app binding of scoped keys. Migration replay preserves both policies.

Key metadata includes `last_used_at` after the first successful request. Successful requests
refresh it at most once per minute, including session grant minting. A refused request leaves
the timestamp alone. Gateway admission with a one-use grant uses the separate grant credential.

`TestPgOrganizationServiceKeyPermissions` and `TestPgOrganizationServiceKeyRotation` each passed
five race-enabled runs on PostgreSQL 17.11 at base `52f8f0b36189` with working-tree changes. The
tests covered the pre-existing key upgrade, migration replay, cross-app and cross-organization
refusals, scoped JSON and CSV output, rotation, last-use refresh, and archive authority. The full
Go race suite and vet passed, and PostgreSQL shutdown was confirmed.
[Permission integration test](../../pkg/appapi/service_key_permissions_test.go)
