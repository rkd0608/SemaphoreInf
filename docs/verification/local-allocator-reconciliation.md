# Allocator intent and reconciliation hardening (CORE-05a, part 1)

On 2026-11-13 the allocator ledger and reconciliation were hardened against lost creates,
incomplete or lagging provider listings, stopped resources, duplicates and wrong-profile
resources. The checkout was `3f752fe` with the working-tree changes. Tests used PostgreSQL 17.11,
an injected provider and a stubbed EC2 endpoint. No cloud resource was used.

## Defects found in the previous behavior

- **Single-page EC2 listing.** `Launcher.List` read one `DescribeInstances` response and
  ignored `NextToken`. Reconciliation treated that listing as complete, so with more instances
  than one page, workers on later pages looked absent.
- **Stopped instances were forgotten.** Each resource had only a `Running` flag, so a `stopped`
  instance on a `running` ledger row became `terminated` without a terminate call. The instance
  and its volume and network interface stayed in the account with no ledger row that would clean
  them up.
- **Premature release.** A `terminating` row was confirmed when its instance was
  `shutting-down` or `stopped`. It was also confirmed when the instance was simply missing from a
  lagging listing. The quota came back before the provider had finished.
- **Eventual consistency.** A just-created instance missing from `DescribeInstances` made its
  `running` row `terminated` at once.
- **Unverified adoption.** An `intent` or `unknown` row adopted `found[0]` even when several
  resources carried its tag. The launch profile was never checked.
- **No recorded intent identity.** Nothing recorded which exact request, idempotency token,
  profile or placement a create used.

## What changed

- **Intent identity.**
  [Migration 0031](../../infra/migrations/0031_allocation_intent.sql) adds these columns, written
  with the intent row before any create:
  - `request_sha256`: a hash of the exact create request, never the agent token;
  - `provider_token`: the allocation ID, which EC2 uses as the client token;
  - `profile_id` and `placement`: from a provider that implements `ProfiledProvider`.

  A trigger refuses any later change to these four columns.
- **Observation phases.** `ProviderResource.Phase` is `pending`, `running`, `stopping`,
  `stopped` or `terminal`. Providers that only set `Running` keep their old meaning. The ledger
  records each pass's observation in `observed_phase`: a phase, `absent` (authoritative) or
  `uncertain`.
- **Complete listings.** A `PagedLister` is read page by page. A failed page, a repeated token or
  an unbounded listing aborts the pass with no ledger change
  ([reconcile](../../pkg/directory/appdir/reconcile.go)).
- **Direct inspection and authoritative absence.** With an `Inspector`:
  - an `intent` or `unknown` row is concluded `absent` only after the grace period, a complete
    listing, and a tag inspection that finds nothing;
  - a `running` row missing from the listing is first inspected; inside the grace period it stays
    `uncertain`;
  - a `terminating` row is confirmed only by a `terminal` phase or an authoritative not-found.
  - An inspection error draws no conclusion.
- **Stopped means owned.** A `stopped` or `stopping` resource on a `running` row is moved to
  `terminating`: its agent tokens are revoked and it is terminated. A `shutting-down` resource
  keeps a release pending until it reaches `terminal`.
- **Unique, verified adoption.** An `intent` or `unknown` row adopts a resource only if it is the
  only live one with the row's tag and its observed profile equals `profile_id`. Otherwise
  nothing is adopted. The row stays charged to quota until every matching resource is terminal.
- **Quarantine before cleanup.** Every live resource that no live row owns is recorded as an
  orphan row before it is terminated. The row carries one of these reasons in
  `quarantine_reason`: `untracked`, `duplicate`, `wrong_profile`, `post_terminal` or
  `late_duplicate`.
- **EC2.** The [launcher](../../pkg/provider/ec2prov/launcher.go) implements all three
  interfaces:
  - It follows `NextToken` with 200-instance pages and lists every state, `terminated`
    included.
  - It maps `shutting-down` to `stopping`, `stopped` to `stopped` and `terminated` to
    `terminal`; an unknown state is an error.
  - It reports each instance's observed profile: image, type, subnet, security groups and
    instance profile.
  - Inspection is by instance ID (`InvalidInstanceID.NotFound` is authoritative absence) and by
    allocation tag across pages.
  - Placement is account/region/subnet; the subnet fixes the zone.

## Evidence

[The PostgreSQL tests](../../pkg/directory/appdir/reconcile_test.go) use a fake provider. It pages
two resources at a time, can fail a page or repeat a token, can hide resources to model listing
lag, reports phases and profiles, supports inspection, and shuts resources down before they
become terminal.

| Test | Observed result |
| --- | --- |
| Intent identity | Each intent recorded a 64-character request hash, the allocation ID as token, and the profile and placement. Two allocations had different hashes. Updates to each of the four columns were refused. A provider without a profile still recorded the hash and token. |
| Incomplete listing | With page 2 failing, the pass returned an error and an empty report. Workers on page 2 stayed `running` and a lost create stayed `unknown`. A repeated page token was refused. A complete listing plus an empty inspection then concluded the lost create `absent`. Four creates were made for four allocations. |
| Listing lag | A fresh running resource missing from the listing stayed `running` (uncertain). After the grace period inspection kept it, and an inspection failure concluded nothing. A release whose resource was `shutting-down` was not confirmed, and quota stayed held. Once terminal it was confirmed by direct inspection. An authoritative not-found ended a running row as an unexpected exit. |
| Stopped resource | A stopped instance on a running row was terminated, not forgotten. The row stayed `terminating` and counted against capacity until the instance was terminal. |
| Unique adoption | Two live resources for one allocation: none was adopted and both were quarantined as `duplicate`. A resource with another profile was quarantined as `wrong_profile`. Both rows settled `terminated` only after every resource was terminal. A unique resource with the recorded profile was adopted. An untracked resource and one outliving its settled allocation were quarantined as `untracked` and `post_terminal`. |

The [EC2 launcher tests](../../pkg/provider/ec2prov/launcher_test.go) page three responses through
`NextToken`, classify all six states, and match the observed profile to `LaunchProfile`. They
also check that an unknown state and a repeated token are refused, and cover inspection by ID
(terminated, NotFound, server error) and by allocation tag across pages.

Four mutations were each caught: confirming a release while the instance is shutting down,
adopting one of several duplicates, accepting a partial listing, and inspecting a fresh
resource without the grace period. The existing allocator, scaler and prepared-fleet tests pass
unchanged. The full `go test -race ./...` passed with PostgreSQL, MinIO, Docker and the compiled
binary, including the real-worker fleet test. Every PostgreSQL run used the registered local job
wrapper, with cleanup confirmed and the job settled.

## Worker stop during a join

Pre-commit verification found a timing race in the compiled worker's agent loop
([durable](../../cmd/sema-app/durable.go)), unrelated to reconciliation. If SIGTERM landed while
the loop was in a rejoin's `join` request, the loop returned the cancelled join
(`appdir: unavailable: join: ... context canceled`) and the process exited 1. The compiled
bootstrap check in `TestPgHostedArtifactUploadOnMinIO` failed once on this, after passing three
times earlier the same day. A stop that cuts short a join or the orphan reap has started nothing,
so the loop now treats it as a clean stop. Errors from closing a running agent's replicas still
surface. A new [unit test](../../cmd/sema-app/agent_stop_test.go) failed before the fix with that
exact error and passes after it. The full race suite was then rerun with the rebuilt binary.

## Not covered yet

- Reservations and expected child resources (volumes, interfaces, addresses) are not recorded
  before create. Their post-cleanup inventory belongs with CORE-05d teardown.
- The account, region and subnet come from the configured launch profile. Nothing yet checks
  them against the instance's observed placement.
- The local process, Docker and exec providers keep the two-outcome `Running` contract and no
  inspection. Their listings are local and consistent.
- No run against real EC2. The stubbed endpoint shows the request shapes and parsing, not AWS
  consistency timing; that belongs to the approved hosted CPU run (CORE-06b).
