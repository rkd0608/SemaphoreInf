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

## Part 2: reservations, children and placement

Later on 2026-11-13, at `c8be775` with the working-tree changes, the rest of CORE-05a and the
inventory half of CORE-05d were added.

- **Reservations and expected children.**
  [Migration 0032](../../infra/migrations/0032_allocation_children.sql) adds two columns, both
  recorded with the intent and both immutable:
  - `reservation`: canonical JSON of the units held (one dedicated resource plus the spec's GPU
    count and type);
  - `expected_children`: the child kinds the provider creates, from `ChildInventory`. For EC2
    these are `network-interface` and `volume`.

  The request hash covers both.
- **Observed placement.** `ProviderResource.Placement` is compared with the intent's placement
  before adoption. A tagged resource in another account, region or subnet is quarantined as
  `wrong_placement`. EC2 reports the reservation owner, the launcher's region and the instance
  subnet.
- **Owned-child inventory before quota release.** With a `ChildInventory`, an allocation becomes
  `terminated` only when its main resource is terminal or authoritatively absent and no child
  remains. The rule holds after a release, after an unexpected exit, and when an
  intent or unknown row's resources are all terminal. On each pass the allocator:
  - deletes every detached child (`available`) and leaves attached or detaching ones alone;
  - keeps the row charged to quota and observed `cleanup_pending` while anything remains;
  - draws no conclusion when the inventory fails.

  An unexpected exit now goes through `terminating` for this check. Orphan rows skip the
  check: a quarantined resource's children carry the tag of the row that owns that tag and are
  settled with it.
- **EC2.** The launcher tags the root volume and network interface at launch with the
  allocation and cluster tags. It inventories tagged volumes and interfaces across pages, plus
  tagged addresses: a volume is gone once `deleted`, the others once no longer listed. It
  deletes or releases detached ones, and treats a not-found as already deleted.
- **IAM.** The hosted-run control role
  ([iam.tf](../../infra/terraform/hosted-cpu-run/iam.tf)) can now:
  - tag volumes and interfaces on launch;
  - describe volumes, interfaces and addresses;
  - delete volumes and interfaces, and release addresses, only when they carry this run's
    cluster tag.

  An offline Terraform assertion checks that scope.
- **Operator teardown.** [The hosted-run orchestrator](../../infra/validation/ec2_run.py)
  previously verified only run-tagged resources, instances and images. Worker volumes and
  interfaces carry only the cluster tag, so a leaked one would have passed as verified empty.
  Teardown now deletes detached cluster-tagged volumes and interfaces after terminating
  instances. Its emptiness check lists them, so a stuck one marks cleanup uncertain.

| Test | Observed result |
| --- | --- |
| Intent identity | The reservation was `{"instances":1,"gpu_count":0,"gpu_type":""}` and the expected children `network-interface,volume`, both refused on update. |
| Release waits for children | A terminated instance that left a detached volume kept its release `terminating` (`cleanup_pending`) with quota held. The volume was deleted, and the release was confirmed only on the next pass. An inventory failure confirmed nothing. A detaching interface was not deleted and held the release until it became detachable and was gone. |
| Unexpected exit | An instance that exited on its own went to `terminating`, kept quota, had its leaked volume deleted and was then confirmed. |
| Wrong placement | A resource in another account was not adopted and was quarantined as `wrong_placement`. Its leaked volume kept the unknown row charged until it was deleted. |
| EC2 launcher | Launch requests tag the volume and interface. The inventory classified seven children across two volume pages, interfaces and addresses, scoped to the allocation's tags. Delete, release and not-found were handled, and invalid kinds or references never reached EC2. Instances report the observed placement. |
| Terraform | `terraform validate` passed, and 5 of 5 offline tests passed, including the new delete scope. |
| Orchestrator | 23 of 23 simulated-cloud tests passed. A detached worker volume is deleted before a verified teardown; a stuck one marks cleanup uncertain. |

Two more mutations were caught: confirming a release without the child inventory, and skipping
the placement check. The full `go test -race ./...` passed with PostgreSQL, MinIO, Docker and the
rebuilt binary.

## Not covered yet

- Reservations are recorded but not yet enforced as per-organization GPU, operation or cost
  limits; that is CORE-05b.
- Snapshots or images a worker might create are not inventoried as children; the launcher
  creates none.
- The local process, Docker and exec providers keep the two-outcome `Running` contract with no
  inspection or child inventory. Their listings are local and consistent.
- No run against real EC2. The stubbed endpoint shows request shapes and parsing, not AWS
  consistency timing or IAM evaluation. Those belong to the approved hosted CPU run (CORE-06b),
  whose draft plan must be re-pinned at freeze because the launcher, IAM and orchestrator changed.
