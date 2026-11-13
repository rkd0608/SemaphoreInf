# ADR-063 — Organization credentials and secret references

Status: Accepted for local Gate A, 2026-11-11. See [plan 16](../plan/16-production-backend.md).

An organization owns a new, immutable `app_tenants` identity. Its generated `org_` ID is
outside the legacy tenant creation grammar. Existing tenants, keys, session paths and CLI
requests continue to work. Organization service keys and local human sessions use separate
credential tables and prefixes. Legacy management and gateway routes do not recognize them.

Gate A uses an explicitly enabled loopback-only operator bootstrap to issue expiring local
human sessions for dummy identities. The operator attests the subject and email. This is the
test identity boundary. Hosted sign-in will replace bootstrap with a verified identity provider.
Users may create an organization and become its first owner in one transaction. Owners may
invite admins, developers and viewers. Admins may invite developers and viewers. An invite has
a hashed token, fixed email and role, expiry, and single-use redemption. Redemption checks the
verified address and inviter's current permission inside the membership transaction.

Service keys have a bounded lifetime, a stored digest, explicit scopes and revocation by key ID.
Return key and invite values only when issued. Serialize organization control writes against
changes to membership and key validity. Recheck authorization at the store transaction. Read
paths derive organization access from credentials and scope every resource query.

Gate A records encrypted, immutable app-bound secret versions. Use a separate local AES-256-GCM
key and bind the ciphertext to organization, app, secret name and version using associated data.
Secret values never enter the spec, audit records, runtime process or read responses. Deploying a
CPU app can bind existing same-organization, same-app version IDs. This writes metadata only.
Require secret-binding authority to change any app that has such bindings, including removing
them. Verify ownership and references and record the successful mutation in the same transaction
as the registry write. No new agent, data-plane or secret-delivery permission is implied.

Invite delivery, managed key storage and actual runtime secret injection remain
later work. A hosted secret rollout
requires a launcher boundary that customer code cannot use to inspect control credentials.

## Local organization lifecycle, 2026-11-12

Owners can rename the organization, change or remove non-owner members, and transfer ownership to
an existing member. Admins can change or remove developers and viewers and can assign either of
those roles. Each operation holds the organization write lock and checks the acting member's
current role inside the transaction. Ownership transfer promotes the recipient and makes the
previous owner an admin in the same transaction. Direct role changes and removal preserve the
owner. Successful mutations write the existing organization audit record in that transaction.
See the [local workflow](../verification/local-organization-onboarding.md#organization-lifecycle-2026-11-12).

An owner can also start an irreversible archive. The request suspends admissions and starts,
and the control-plane sweeper waits for session settlement, confirmed replica removal, and
terminal allocation state. Archive preserves records under the existing read and credential
revocation permissions. [Archive verification](../verification/local-organization-archive.md)

## OIDC browser identity, 2026-11-12

The hosted API mode exchanges a PKCE-bound authorization code with one configured HTTPS issuer.
Verified issuer and subject map to an internal membership identity. Verified email is used for
invitation matching. The browser receives a short-lived, revocable server-side session in a
host-only secure cookie. The organization authority checks the current membership role on use.
Hosted organization creation requires an allowlisted provider subject. Configuration and proof are
recorded in [Hosted OIDC browser sign-in](../verification/local-hosted-identity.md).

## Service-key permissions, 2026-11-12

New service keys use separate permissions for app metadata, logs, usage, deployment, session
minting, and secret binding. Log and usage permissions support an app binding. Organization
archive stays an owner operation. Existing `apps:read` keys retain access to logs and usage
across migration and rotation. Successful use updates key metadata at most once per minute.
[Local verification](../verification/local-organization-onboarding.md#service-key-permissions-and-last-use-2026-11-12)
