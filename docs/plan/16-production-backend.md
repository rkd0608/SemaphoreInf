# 16 — Production backend for customer apps

Proposed 2026-11-11. Build the backend before wiring customer-facing console actions. The first
release should let one pilot team create an organization, invite a teammate, deploy a container
from CI, operate the app, and account for its usage. Use the same APIs from the CLI and the
[console](15-web-console-and-live-logs.md). The customer brings a container image, its start
command, and an app spec. Keep the [black-box contract](../adr/0056-black-box-realtime-app-contract.md).

Gate A's [local registration path](../verification/local-organization-onboarding.md) and
Gate B's [bounded local rollout, rollback and traffic controls](../verification/local-deployment-staging.md)
are implemented and verified. Gate C covers customer operations and visibility. Hosted identity,
secret materialization and provider lifecycle are still open.

Gate C's [local organization operations reads](../verification/local-organization-operations.md)
now expose app status, recent log snapshots, settled usage totals and bounded UTC-window reports
with CSV export. PostgreSQL tenant isolation and ledger reconciliation passed. The user deferred
the console on 2026-11-11 and prioritized backend implementation and hardening. Live logs remain open.

## Starting point and system boundaries

| Area | Implemented or verified today | Production work proposed here |
| --- | --- | --- |
| Identity | Operator-created tenants and hashed bearer keys. The same key grants management and session access. [ADR-058](../adr/0058-app-registry-and-deploy-api.md) | Human membership, invitations, scoped credentials, secret references, audit and revocation. |
| Deployment | One current spec per globally named app, with a version counter. Existing sessions pin to a replica generation. [Registry](../../pkg/directory/appdir/registry.go), [admission](../../pkg/directory/appdir/sessions.go) | Stable app IDs, immutable revisions, async operations, explicit promotion and rollback. |
| Operations | Tenant-scoped app status, Docker log snapshots, and metered session rows. [S5 local checks](14-s5-pilot-readiness.md#local-verification-2026-11-11) | Deployment and session diagnostics, contained-worker logs, lifecycle controls and report export. |
| Fleet | Fenced Postgres authority, real CPU Docker scaling, a Modal CPU rehearsal, and individual GPU serving proofs. [S4.3](../verification/s4-3-demand-scaling.md), [Moshi](../verification/s3-moshi-result-20261108b.md) | Fair quotas, multi-tenant load evidence, production worker isolation and a qualified GPU fleet. [S4.5 result](../verification/s45-fleet-result-20261108b.md) |

```text
CLI / CI / console -> management API -> Postgres authority -> controller -> GPU provider
Session client     -> realtime gateway -> authorized, ready replica
Replica agent      -> scoped agent API -> lifecycle, logs and reconciliation
```

Keep the Go control plane modular and Postgres authoritative for access, admission, desired
state, ownership and usage. Serve traffic in separate gateway processes. Keep provider
credentials in the controller and database credentials out of worker sandboxes. Asynchronous
jobs may have at-least-once delivery. Each durable state change or external effect has its own
identity and reconciliation rules. The console consumes this backend in a later slice.

## 1. Organizations, access keys and secrets

**Organization lifecycle.** Use the existing tenant boundary as the backing organization ID.
Keep human identity keyed by the identity provider's issuer and subject. After verified sign-in,
an eligible pilot user creates an organization and becomes its first owner in one transaction.
Allow a person to belong to multiple organizations. Use immutable IDs for access checks.
Support organization rename, owner transfer, member list, role change and removal. Require one
owner at all times, including concurrent changes. An owner can archive an organization after
draining resources. Usage, audit and deletion follow the organization's retention policy.
Use a managed OpenID Connect provider for sign-in and keep the product's authorization in the
control plane. Use authorization code with PKCE and a short-lived server-side browser session.
[OpenID Connect Core](https://openid.net/specs/openid-connect-core-1_0.html) ·
[OAuth security guidance](https://www.rfc-editor.org/rfc/rfc9700.html#section-2.1.1)

**Invitations and roles.** Owners manage ownership and organization closure. Owners and admins
manage membership and credentials. Developers deploy and operate assigned apps and can use
authorized secret references. Viewers inspect allowed app status, logs and usage. Keep usage
download and log access as explicit permissions so they can be narrowed. Invite by verified
email with a single-use token stored as a digest, an expiry and a fixed role. Accept only after
sign-in as that verified email. Recheck that the invitation is still valid and the inviter's
authority still permits the grant. Redeem and add membership atomically. Provide list, cancel
and resend with a new token. Audit actor, action, target, time, result and request ID. Keep token
values and invite links out of logs. Restrict organization creation to the pilot onboarding
path until abuse and billing controls are ready.

| Credential | Use and boundary | Lifecycle |
| --- | --- | --- |
| Human browser session | Signed-in operator with organization membership and role. | Short-lived, revocable, same-origin secure cookie. Check membership on use and during long-lived log streams. Protect mutations against CSRF. |
| Organization service key | CI or automation. Scopes such as `deploy:write`, `logs:read`, `usage:read` and `session:issue`, optionally restricted to apps. | Generate high-entropy keys, show the value once, store a verifier, and list only metadata. Support expiry, last-used time, overlapping rotation and immediate revocation at the authority. Verify a bounded propagation time at every consumer. |
| Session credential | An application backend authorizes an end user to connect to a specific app and environment. | Short-lived, bound to app, audience and purpose. Validate at admission and keep management authority separate. Document the client credential transport for each supported protocol. |
| Worker and provider credentials | One worker identity bound to an allocation and its permitted operations. A separate controller identity provisions GPU resources. | Short leases, rotate or revoke on retirement. Give worker requests only the capabilities needed for their allocation. Keep credentials out of model environment, logs and customer responses. |

**Customer secrets.** Store a named, versioned reference in the deployment spec. Keep value
storage behind a secret service using managed KMS. Store encrypted values or external secret
references plus version and scope metadata. Bind ciphertext and authorization to immutable
organization and secret-version IDs. Reserve separate permissions for setting a value, binding
it to an app, and authorizing the launch that consumes it. Treat deploy permission as sensitive:
someone who can change an app's command can make it reveal its attached secrets. Only trusted
deployers may change secret-bearing apps. Return metadata, never values, from management reads.
Audit rotations, reference changes, and runtime retrieval without recording plaintext.
[KMS encryption context example](https://docs.aws.amazon.com/kms/latest/developerguide/encrypt_context.html)

Separate registry pull credentials, build-time credentials and runtime secrets. V1 deploys a
prebuilt OCI image. A trusted component uses a registry credential only to pull the pinned
image. At startup, a trusted launcher resolves only the runtime secret versions bound to that
app revision and allocation. Inject via a restricted file or, when the app requires it, a
dedicated environment variable. The model can read its own assigned secrets by design. Keep
platform and cross-tenant credentials in a trust boundary the model cannot inspect. The current
contained harness runs a model and agent in the same outer sandbox. Filtering `SEMA_*` from the
model environment is useful hygiene. Production must separately prove process, credential,
filesystem and network isolation against untrusted customer code.

Rotate by creating a new version and deploying a revision that references it. Support an
emergency revoke that blocks further materialization. A running process may already hold the
value, so incident response can explicitly stop affected instances and revoke the upstream
credential. Block rollback if its required secret versions are disabled. Use tenant-scoped
audit queries and never place secret values in spec history, build layers, shared caches,
provider tags, URLs or telemetry.

## 2. Deployments and rollback

1. **Prepare.** Give the customer one `deploy` command using a reusable app spec. It carries
   the image, command, port, protocol, readiness check, GPU profile, session capacity,
   warm/max replica settings and named secret references. Start with the existing WebSocket
   data path. Resolve an image tag at deploy time and freeze the digest, or accept an explicit
   digest. Validate access, schema, supported GPU and protocol, secret bindings, registry
   access and budget. Put slow artifact preparation in a tracked phase. Return concise,
   actionable failures.
2. **Record.** Create an immutable revision with the resolved image and spec, runtime secret
   versions and allocation policy inputs. Store the desired revision and a deployment
   operation in the same transaction. Scope idempotency keys to the organization and operation,
   bind them to the request body, and return the same operation for a matching retry. A
   different body with the same key conflicts. Return an operation ID and stable app endpoint
   on acceptance. The CLI can wait or resume watching using that ID.
3. **Warm.** Prepare the artifact before allocation where feasible, then allocate the
   candidate's configured readiness floor. Observe provider capacity, agent registration,
   device checks, startup and health as separate phases. Probe through the gateway's worker
   network path with a tenant-safe test when available. Expose timestamps and safe reason
   codes. A candidate that fails or times out leaves the previous active revision serving.
4. **Promote.** Track desired and active revisions separately. Atomically change the active
   pointer once the candidate meets the readiness gate. Verify the current admission mode,
   revision and tenant quota in the same transaction as each session's slot claim, including
   queued requests. Existing sessions keep their original replica and generation. Drain the
   old revision, then release it and confirm terminal provider state. Permit temporary
   rollout surge only within an explicit quota. If the app cannot afford overlapping capacity,
   report that constraint and require an explicit maintenance rollout choice.
5. **Recover.** Allow status, cancellation before promotion, and rollback to a named previous
   revision. Rollback uses the same validation and readiness gate, including current secret
   validity. A cancelled or superseded job cannot promote later. Serialize conflicting actions
   with app revisions or compare-and-set state and reconcile incomplete cleanup after restart.

Expose operation states such as `validating`, `preparing_image`, `waiting_for_capacity`,
`starting`, `ready_to_promote`, `serving`, `draining_previous`, `complete` and `failed`.
Deployment history should show who initiated the change and what changed, with secret references
only. Keep the old CLI/API compatible during migration. Backfill each current app as one active
revision and add stable app IDs internally before introducing namespaced display names or URLs.
Existing session URLs keep working until a separately managed migration. Future source builds
can publish to the same image contract.

The first API contract should cover organization and membership resources, invitations,
service keys, secret versions, app revisions, deployment operations and session credentials.
Use organization-scoped management paths such as `/v1/orgs/{org}/apps/{app}/deployments`.
Long-running changes return `202 Accepted` and an operation URL. Use stable error codes for
role denial, version conflict, quota, app paused, capacity unavailable and unsupported
capabilities. Refuse cross-organization object lookups without disclosing the object's
existence. Use the same authorization check for lists, downloads, SSE and mutations.

## 3. Day-two operations and customer visibility

| Action | Customer-visible behavior |
| --- | --- |
| Pause admissions | Reject new sessions promptly. Let admitted sessions finish and retain the configured warm capacity. Show the effect on active traffic and capacity cost. |
| Resume admissions | Re-enable traffic against the current active revision once its minimum readiness is met. Show when capacity is still warming. |
| Suspend app | Stop admitting, drain existing sessions and release capacity. Show draining and cleanup until the provider confirms release. Resuming may cold-start. |
| Restart / redeploy | Replace replicas by revision or generation, with an explicit drain policy. A destructive force stop requires separate permission, a reason and audit. |
| Roll back / delete | Rollback follows normal promotion. Delete blocks new traffic, drains and reconciles resources, then archives metadata under retention policy. |
| End one session | Authorized termination closes a single session with an explicit reason and settles usage once. |
| Pause / resume a live model session | Expose only when an app advertises a qualified integration with a defined acknowledgement and recovery boundary. Resident pause keeps state in the same live worker. Process-loss recovery needs its own proof. Unsupported controls return an explicit capability error. |

Expose app health, desired versus active revision, readiness and available slots, recent
deployments, sanitized failures, active session count, and paginated session metadata with
duration and end reason. Add filters by revision and replica to the
[live-log plan](15-web-console-and-live-logs.md). Keep app output opt-in with bounded retention.
Show lifecycle events such as deploy failed, app suspended, quota reached and provider capacity
unavailable. Start with an in-product timeline and a few alert rules. Add outbound webhooks,
alert routing and log export when the pilot needs them. Keep health, events and query surfaces
available when a log stream is unavailable.

Track admission wait, refusal reasons, disconnects, startup phases, queue depth, GPU allocation
state, metered session-minutes and log delivery lag. Report first audio/video and semantic success
only from measured client or opt-in app signals. Offer a UTC-window usage export with session
IDs and totals that reconcile with the ledger. Keep projected compute cost, measured usage and
provider invoice data separately labeled. Support requests should use app, deployment, replica
and session IDs. Keep raw media out of operational history.

## 4. Scale and multi-tenant isolation

- **Admission and fairness.** Set per-organization and per-app limits on concurrent and queued
  sessions, admission rate, GPU units, warm replicas and outstanding operations. Enforce hard
  capacity in Postgres in the transaction that reserves the session or allocation. Bound queue
  wait and return a documented quota or capacity reason. Give each tenant a fair turn for
  scarce provisioning capacity. Cap tenant requests, log rates, streams and exports so
  support traffic cannot starve admission or worker lease renewal.
- **Autoscaling.** Start with the current held-sessions plus live-waiters model and declared
  slots per replica. Track pending starts as supply while measuring ready slots separately.
  Size the warm floor from measured provision, load and recycle times and the agreed latency
  target. Keep a cooldown for empty replicas and apply backoff to repeated startup failures.
  Distinguish GPU scarcity from failed app startup and stop new allocations on budget or
  authority failure. Never evict an admitted session just to scale down.
- **API, data and failure isolation.** Run API and gateways as separate scalable services behind
  TLS. A connected stream stays pinned to its gateway and replica. Drain gateways during
  maintenance and surface explicit connection loss if a gateway or replica dies. Keep one
  Postgres writer and a fenced controller owner per launch partition. Use managed failover,
  tested backups, bounded connection pools, tenant indexes, cursor pagination and retention.
  Serve heavy reporting off the admission path. Use connection, queue and lag metrics to
  decide when to partition logs or usage and when to split the fleet into independently
  fenced cells. Route an app to one authoritative cell at a time. Cross-cell quotas require
  central reservation or explicit capacity budgets per cell.
- **Capacity evidence.** Size a CPU load fixture against a declared workload envelope:
  organizations, apps, concurrent sessions, starts per second, session length, deploys per
  minute, and logs per second. Increase one dimension at a time, include an abusive tenant,
  and measure p95/p99 admission latency, queue and provisioning time, error reasons, headroom
  and how long recovery takes. Exercise concurrent deploy/pause and admission, gateway and
  controller restarts, database failover, slow logs and provider ambiguity. Verify tenant
  isolation, no oversubscription, exactly-once metering and terminal cleanup. Set production
  limits and SLOs from the result and separately qualify the actual GPU fleet under its own
  load and cost envelope.

## 5. Infrastructure and GPU provisioning

The [owned GPU worker proposal](17-owned-gpu-workers.md) reflects the user's subsequent direction
to have SemaphoreInf own the worker lifecycle on rented GPU infrastructure. Use it for the hosted
worker recommendation and qualification sequence. The Modal path below is historical context.

Start in one region with managed Postgres, a KMS-backed secret service, an OCI registry or
approved registries, artifact storage, TLS ingress, and independent API, gateway and
controller deployments. Use versioned infrastructure configuration with separate development,
staging and production identities. Put protected database, provider and management endpoints on
private networks or equivalent authenticated paths. Keep app endpoints behind the gateway.
Track deploys, database restore, provider capacity and spend in operator runbooks.

**GPU supply.** Use Docker and fake-provider checks on CPU. Treat Modal as the first hardware
candidate because the adapter, CPU topology and single-GPU model serving have prior evidence.
Qualify its worker boundary, network access controls, supported GPU class and image/secret
handling before accepting untrusted apps. If the provider cannot meet those requirements,
select another provider behind the same allocator interface. Offer an operator-approved
catalog of region, GPU type/count, CPU, RAM, disk and network policy. Match the selected
profile explicitly. Report unavailable capacity and never silently substitute a GPU or region.
[Modal Sandboxes](https://modal.com/docs/guide/sandboxes) ·
[Modal networking controls](https://modal.com/docs/guide/sandbox-networking)

**Allocation lifecycle.** The controller calculates desired replicas and records a durable,
budgeted allocation intent before requesting one isolated worker. The provider request is
bound to the exact revision, profile and allocation ID. Verify worker identity, actual device
allocation, image and revision, and reachability from the gateway before readiness. Keep
trusted agent credentials and ingress authorization outside the untrusted model boundary.
Limit worker privileges and egress and block paths to control-plane data and infrastructure
metadata. Default to one tenant per worker and keep the dedicated GPU policy for the initial
qualified profile. When a create outcome is uncertain, count it against quota and reconcile by
provider identity. Release via drain, terminate and verify. Keep reservations for unresolved
allocations. Use the [existing allocator ledger](../adr/0059-replica-allocator-ownership.md)
for this ownership path.

**Warm capacity and cost.** Prebuild dependency layers and pin model artifacts where the app
supports it. Prepare caches outside expensive GPU time when possible. Scope caches by tenant
and artifact identity, expose a read-only prepared cache where feasible, and keep credentials,
mutable private data and raw media out of shared storage. Track provision, pull, cache fetch,
load, ready and recycle separately. Use count limits plus an estimated cost budget for warm,
starting, unknown and terminating capacity. Alert on overruns and reconcile actual provider
charges asynchronously. The retained S4.5 attempts already show why startup work needs
stage-specific evidence. The [Moshi rehearsal](14-s5-pilot-readiness.md) stays on the backlog
and does not qualify a multi-tenant GPU fleet.

## Proposed implementation order

| Gate | Deliverable and exit condition |
| --- | --- |
| A. First backend build | On local CPU, create two organizations, redeem an invite, mint and revoke a scoped CI key, register a dummy secret version, and deploy one echo app with only the authorized reference. Prove the other organization and a viewer cannot obtain access. Record the audit trail and preserve existing CLI clients. Use a local test identity and secret backend. |
| B. Safe rollout and traffic control | Add immutable revisions and operation status, promotion, rollback, pause admissions and drain/suspend. Keep a live session pinned while changing the revision and prove the new admission decision and cleanup under races and restart. |
| C. Customer operations | Add the state and timeline APIs, contained-worker and replayable logs, and the usage export. Prove bounded behavior under load. Wire the console to these verified APIs when selected. |
| D. Production fleet and pilot | Deploy one region under a reviewed infrastructure plan. Prove authenticated worker ingress, untrusted-workload isolation, quotas, provisioning, failover and terminal cleanup. Run CPU multi-tenant load first, then a separately approved exact-profile GPU fleet proof. Agree on the named team's scope, SLOs, retention, support owner and spend before opening traffic. |

The first code change should cover the organization-to-deploy path in gate A. Before
implementation, write ADRs for the new identity and secret trust boundaries, and the
revision/admission transaction. During pilot planning, confirm identity provider, invitation
delivery, runtime secret injection needs, data retention, first workload and deployment region.
