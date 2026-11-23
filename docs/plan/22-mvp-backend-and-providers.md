# Plan 22 — The MVP backend: real console data, GPUs on AWS and Nebius

Selected by the user on 2026-11-19. Related: [Plan 18](18-platform-blueprint.md) (the master
checklist), [Plan 21](21-hosted-product-experience.md) (the product and console design),
[ADR-100](../adr/0100-one-control-plane-regional-edges.md) (topology),
[ADR-101](../adr/0101-clickhouse-for-console-time-series.md) (console time series),
[ADR-082](../adr/0082-machine-provider-boundary.md), [ADR-088](../adr/0088-nebius-second-provider.md).
Real-environment cases, metrics and gates: [the run matrix](22-real-environment-run-matrix.md).

## The MVP, in one journey

> A team deploys a voice model's container on a GPU (AWS or Nebius), talks to it over WebRTC
> or WebSocket, watches it live in the console, survives a worker or gateway failure, and is
> billed per minute.

Every item below is judged by whether this journey works end to end with real data.

## Decisions (user, 2026-11-19)

- **Backend first**, after one mockup review: the console mockup is redone in the existing
  console's exact look (lean pages, detail nested one level down) and approved before any
  console code changes. The approved mockup fixes the data the backend serves.
- **One control plane, regional edges, providers behind adapters** (ADR-100). Nebius joins as
  GPU workers on the AWS control plane for the MVP.
- **Nebius GPU: L40S.** The account is ready. The exact preset, region and quota are read by
  the read-only profile check before anything is paid for.
- **AWS GPU: L4 or A10G class** for the smaller voice model; H100 work waits.
- **ClickHouse** holds the console's time series; PostgreSQL stays the truth (ADR-101).
- **Live and staging tests are paused** until the user's network is reliable. Everything here
  is built and verified locally first; each paid run needs its own approval.

## What exists

- Admission, session pinning, warm reuse, rollout, usage settlement, organizations, keys,
  grants, the CLI and the console (Plans 18–21).
- The provider boundary (ADR-082): ledger, typed outcomes, profile catalog, capability checks,
  reconciliation; the EC2 adapter, self-enrollment and private routes; a Docker and an exec
  adapter for local work.
- Session timing settled per session (OPS-08) and fixed-label Prometheus metrics.
- For Nebius: a Terraform smoke root and a read-only profile check; no adapter yet.
- No GPU worker has run on EC2; ClickHouse runs only in the dev stack.

## Work

Each item: an ADR where a design choice is made, tests first, local verification, one commit,
a Plan 18 progress note. A box is ticked only when its acceptance passes.

### A — Console data (real numbers behind the approved mockup)

- [x] **P22-A0 — Mockup in the console's own look.** A canvas that reuses the current console's
  components, colors, type and spacing (`console/`, demo at `127.0.0.1:5173`): Overview, App
  (Live nested in its tabs), Sessions, Fleet, Usage and cost. Lean pages; detail one click
  down. No change to `console/` until the user approves it. Output: the list of numbers and
  actions each screen needs, which A1–A5 serve.
  - **Mockup ready for approval, 2026-11-20** ([canvas](https://claude.ai/artifact/YQuW2roJsipfLsVy76yJ11)).
    Built on the console's own stylesheets (`console/src/styles`, copied, unchanged) and its
    markup classes: Overview, the app's Overview, Sessions and Workers tabs, session and worker
    detail one click down, the Logs tab followed live, and a data map of every number and
    action with the endpoint that serves it (built: A2, A3, A6; planned: A4 timings and GPU,
    A5 cost, C1 drain and replace). The existing navigation is kept; the app gains two tabs.
    No cloud choice anywhere: workers show hardware and region. `console/` is untouched until
    approval.
  - **Approved by the user, 2026-11-20** (b1d73cb); built as P22-D1.
- [ ] **P22-A1 — Event outbox and ClickHouse** (ADR-101). Outbox rows written in the same
  transaction as each session, worker, deployment and scaling change; a shipper that copies
  them to ClickHouse exactly once; per-minute rollups by organization, app and revision.
  Acceptance: a local load run's ClickHouse counts equal PostgreSQL's settled sessions and
  allocations exactly; ClickHouse down for a minute loses nothing and blocks nothing.
  - **Built, local, 2026-11-19.** Migration 0059: an `app_events` outbox filled by PostgreSQL
    triggers on sessions (admitted, moved, connected, ended), replicas (each state, suspect)
    and allocations (each ledger state), so every path writes in its own transaction and a
    rollback writes nothing. The migration runner now keeps `$$` function bodies whole.
    `pkg/telemetry`: a ClickHouse HTTP client (endpoint and database validated, credentials
    only from `SEMA_CLICKHOUSE_USER`/`PASSWORD`), raw events in a ReplacingMergeTree keyed by
    event ID with a per-batch insert token, and per-minute rollups by organization, app,
    revision and kind that count distinct event IDs, so a re-sent event never counts twice.
    The shipper marks a batch only after ClickHouse has it, backs off while it is down, prunes
    shipped events after 7 days and any event after 30, and runs in every controller
    (`--clickhouse-url`; without it the controller only prunes). Tests: triggers and rollback,
    read/mark/prune on PostgreSQL; resend after a failed mark, outage and recovery, prune-only
    mode; a late-committing lower event ID still ships; a row ClickHouse refuses is quarantined
    while an outage never is; deletions are recorded; and against the dev ClickHouse, a
    1,234-event outbox shipped through a refusing proxy by two racing shippers with equal
    counts. Waiting and deployment events followed on 2026-11-20: triggers write
    `session.waiting`/`session.waiting_ended` from `app_waiters`, `deployment.staged`/
    `cancelled`/`superseded` from deployment operations, and `deployment.promoted` from the
    active-revision pointer change (migration 0072). Open: the acceptance's local load run, and
    gateway refusal events (a refusal happens before any durable row).
- [x] **P22-A2 — Console read API.** Scoped endpoints for the screens: organization and app
  summaries, time series windows, session list and timeline, fleet list and worker timeline,
  activity, cold start by step. Acceptance: every number on the approved mockup comes from
  one endpoint; a viewer of one organization never reads another's.
  - **Built, local, 2026-11-19** ([ADR-102](../adr/0102-console-read-api.md)). `GET
    /v1/orgs/{org}/` `summary`, `series` (ClickHouse rollups, windows 1h/6h/24h/7d with fixed
    buckets, zero-filled, server-side parameters), `sessions` (keyset pages) and
    `sessions/{id}` with its timeline, `workers` (phase from ledger and replica) and
    `workers/{id}` with its timeline, `activity` (pages). Migration 0060 adds the indexes.
    Every read is `apps:read`, organization-scoped, with internal fields removed; unknown or
    repeated query parameters are refused before the store; `series` authorizes first and
    answers 503 when ClickHouse is absent or failing. Tests: another organization's owner gets
    404 on every read, anonymous 401, keys without `apps:read` 403; 122 sessions and their
    events page without repeats or gaps; worker phases; series buckets, scope, re-sent
    batches and an injection attempt against the dev ClickHouse. The mockup's remaining numbers
    were added later: first output and latency (A4), cold start (ADR-109), and cost (A5); their
    own live acceptance stays with those items.
  - **Cold start by step added, 2026-11-20** ([ADR-109](../adr/0109-cold-start-by-step.md),
    [report](../verification/local-cold-start-by-step.md)): `GET /v1/orgs/{org}/cold-start`
    aggregates the launch milestones already recorded in the allocation and replica timelines
    per step with nearest-rank medians; the worker detail carries the same milestones.
  - **Local stack with ClickHouse, 2026-11-20** ([report](../verification/local-stack-clickhouse.md)):
    the Plan 20 stack starts a per-run ClickHouse 24 service and passes `--clickhouse-url` and
    the credential to both the API and the controller; `stack.py check` reaches ready and tears
    down with nothing left. Together with cold start, A4 timings and A5 cost, every mockup number
    now has an endpoint and the stack runs it. Ticked.
- [x] **P22-A3 — Live stream.** Server-sent events from the outbox, filtered by organization
  and role, resumable after a reconnect. Acceptance: a state change appears within 2 s; a
  dropped stream resumes without gaps.
  - **Built, local, 2026-11-19** ([ADR-103](../adr/0103-live-streams-in-commit-order.md)).
    `GET /v1/orgs/{org}/events/stream?app=` (server-sent events, `apps:read`). Migration 0061
    records each event's transaction; a reader takes only rows below the snapshot's `xmin`,
    so a late commit is never skipped and nothing is delivered past an open transaction.
    Cursors are SSE event IDs (heartbeats carry them), resumable with `Last-Event-ID` on any
    API instance; `?since=` replays up to an hour; pruning records a watermark and a cursor
    behind it gets a `gap` event. Polled every 500 ms, heartbeat 15 s, authorization
    rechecked every 30 s, 30-minute lifetime, 10 s write deadline for slow readers. Tests:
    hold-back behind an open transaction, aborts, 1,234 events resumed alternately through
    two store instances without repeat or gap, gap reporting, and end to end through the API
    (arrival well under 2 s, another organization refused, resume after a drop).
- [ ] **P22-A4 — Measurements.** Gateways report each session's first output, turn latency and
  worst gap; worker agents report GPU use and memory (NVIDIA management library) every 10 s.
  Acceptance: the console's numbers match the load client's own measurements within the
  stated error.
  - **Built, local, 2026-11-20** ([ADR-107](../adr/0107-session-and-gpu-measurements.md)). The
    gateway measures each session from message boundaries only: first output, first answer,
    reply time per exchange (first 200 kept) and longest silence. First output is written as
    soon as it happens; the final record before release, so `session.ended` carries it to
    ClickHouse. Reads: summary latency (last 15 minutes), per-bucket medians on `series`, and a
    session's timing. Each worker's agent reads `nvidia-smi` every 10 s and reports through its
    epoch credential (`gpu_sample`); the directory keeps the latest reading and a 15-minute
    trend, fenced by epoch and throttled. Console: First reply on both Overviews, a session
    Timing card with reply bars, GPU use on Workers, GPU use and memory on Worker detail.
    Tests: timeline rules; the gateway's numbers match the client within 25 ms end to end;
    Postgres record, fencing and isolation; ClickHouse medians with re-sent rows; `nvidia-smi`
    parsing; GPU store, history bound and fencing; the agent loop; console schemas and
    formatting. Open: cold start by step; the acceptance run against a load client on real
    GPUs (needs an approved live run).
  - **Cold start by step added, 2026-11-20** ([ADR-109](../adr/0109-cold-start-by-step.md),
    [report](../verification/local-cold-start-by-step.md)): launch milestones from the existing
    allocation and replica timelines, aggregated per step with nearest-rank medians and shown on
    the app Overview and worker detail. Open: the acceptance run against a load client on real
    GPUs.
- [ ] **P22-A5 — Cost.** Each worker's billed time at its profile price, split across the
  session-minutes it served, with the rest shown as idle warm cost; budgets with alerts.
  Acceptance: cost per session-minute and idle cost add up to the providers' billed time.
  - **Built, local, 2026-11-20** ([ADR-108](../adr/0108-cost-attribution.md),
    [report](../verification/local-cost-attribution.md)). The allocation ledger and its frozen
    reservation price are the only inputs: the billed interval is walked in wall-clock minutes
    and each minute is split equally among the settled sessions overlapping it, so session plus
    idle equals billed for every row. `GET /v1/orgs/{org}/costs` (window 1h/6h/24h/7d/30d,
    organization and app scope) returns totals and per-app/revision groups; `costs/budget`
    reads and sets a monthly limit with an alert percentage (owners and admins). Migration 0065
    adds the budget table and guarded indexes; every controller checks budgets once a minute and
    writes at most one `cost.budget` outbox event per period and level, atomically claimed. The
    Usage page gains billed, serving, idle and per-session-minute tiles, cost by app and
    revision, and the budget meter; demo mode serves the same invariant. Tests: the minute split,
    concurrency, window clipping and unpriced workers without a database; PostgreSQL totals,
    organization isolation, alert idempotency and role refusals; an API route test including the
    real organizations; a demo-transport test. Full Go race suite, lint on new code, console
    tests and build pass. Open: reconciling against a real provider invoice and a load run on
    real GPUs, which need an approved live run; the in-band alert has no email or pager
    delivery, and budgets do not block creation.

- [ ] **P22-A6 — Live app logs, like Modal** (user, 2026-11-19; Plan 18 LOG-01/LOG-02). Each
  replica's stdout and stderr captured in batches bound to the agent epoch, replica and
  process, with retried batches deduplicated, line, byte and rate limits, and loss markers when
  collection drops data. Followed live over the same resumable stream as A3 (event IDs,
  `Last-Event-ID`, heartbeats, authorization rechecked, slow readers closed), with replay of a
  short window. `sema-app logs --follow`, and `deploy` streams the new revision's start-up
  output; the console's Logs tab after the mockup. App output stays opt-in and untrusted
  (ADR-067); platform events stay separate from app lines. Acceptance: a line printed by the
  app reaches a following CLI within 2 s; a reconnect through another API instance resumes
  with no gap or duplicate; a flood is cut at the limit with a loss marker, and serving is
  unaffected. Built together with A3.
  - **Built, local, 2026-11-19** ([ADR-103](../adr/0103-live-streams-in-commit-order.md)).
    The agent follows each Docker replica's output (`docker logs --follow --timestamps`,
    restarting from the last line seen), queues at most 2,000 lines, and sends numbered batches
    of up to 256 lines and 32 KiB every half second through a new `log_batch` agent call
    (token and prepared-worker paths). The store (migration 0062) keeps a batch only from the
    replica's current owner for an opted-in organization app, ignores a repeated number,
    redacts credentials, cuts lines at 8 KiB on a character boundary, caps 1 MiB per replica
    per minute as a loss marker, and follows retention and opt-out (with a gap watermark).
    `GET /v1/orgs/{org}/apps/{app}/logs/stream` (`logs:read`, app-scoped keys included; a
    notice when output is off) and `sema-app app logs --org O --name A --follow [--since S]`,
    which resumes with the last event ID, backs off, and treats 45 s of silence as a dead
    connection. Tests: a line reaches a follower in about 60 ms; a 20,000-line flood ends with
    every line either kept or counted as dropped; batching, retries, incarnations, off pause;
    the Docker follower against a scripted runtime; CLI replay, resume, refusal, revoked
    access, outage and silence. `deploy --follow` now streams the new revision's start-up output
    through the same resumable stream (requires `--org`; `--since` supported), with a CLI
    validation test. Open: the contained fleet agent, a live run, and the end-to-end
    within-2-s acceptance against a real app.

### B — GPUs and providers

- [x] **P22-B1 — Provider adapter contract, generalized.** The conformance kit (PROV-07) runs
  any adapter's recorded fake; worker identity is a verifier interface (PROV-03); route facts
  are provider-neutral (PROV-04); a revision lists the providers and GPU types it allows.
  Acceptance: EC2 passes the kit unchanged; a revision placed only on a provider it does not
  allow is refused before intent.
  - **Built, local, 2026-11-19** ([ADR-104](../adr/0104-provider-adapter-contract.md)). The kit
    (`pkg/provider/internal/conformance`) takes a `Fixture` (adapter plus its provider's
    recorded fake with fault switches) and runs lifecycle plus a fault matrix: lost create
    reply, repeated create, capacity/quota/invalid-profile refusals (typed, nothing made),
    paged listing, foreign and untagged machines, termination in progress, a failing child
    deletion, an unknown reference; and `CheckIdentity` for verifiers (genuine proof, another
    machine, another challenge, empty). EC2's recorded fake models client-token idempotency,
    tag filters, paging, `shutting-down`, detached volumes and STS signature checks; the EC2
    adapter passes with no adapter change. Deliberately broken fakes (no idempotency, instant
    termination, no failing delete, no signature check) each fail the kit. Route facts are now
    `WorkerRoute` with private or public reach, and a `gateway_only_ingress` capability stands
    in for a private network. App specs take `placement.providers` and `placement.gpu_types`;
    a profile outside them is refused before intent (PostgreSQL: zero intents, the revision
    never reaches the provider); adapters declare `aws` and `local`. Acceptance met locally
    (764fd73); Nebius's fake and verifier followed in B3. A live EC2 smoke stays with PROV-07.
- [ ] **P22-B2 — GPU worker image and AWS GPU profile.** One worker bootstrap with the NVIDIA
  driver, container toolkit and device check (PROV-05, CORE-02b/c); an L4 (`g6`) or A10G
  (`g5`) profile; the smaller voice model as the fixture app. Acceptance locally: the image
  builds and passes its preflight in a simulated host; live: one approved run.
  - **AWS L4/A10G catalog examples, 2026-11-20:** `infra/provider-catalog/aws-gpu-l4.json`
    (`g6.xlarge`, L4, $0.8058/h) and `aws-gpu-a10g.json` (`g5.xlarge`, A10G, $1.006/h) parse
    through the provider catalog, pin one accelerator, declare billing and carry no credential;
    a test validates both. The Nebius image recipe already exists. The AMI/agent pins are
    placeholders and the approved image build plus one GPU run remain open.
  - **GPU bootstrap and L4/A10G profiles built, 2026-11-21** ([ADR-113](../adr/0113-pinned-gpu-worker-bootstrap.md)).
    `provision.sh` gains a `WORKER_GPU=l4|a10g` mode with required SHA-256 pins for the driver
    `.run` and toolkit tarball, DKMS install, Docker NVIDIA runtime, CDI generation and a baked
    profile that `worker-preflight` verifies. `infra/worker-ami/gpu/{l4,a10g}.json` pin driver,
    toolkit, Docker, GPU model and memory; a test validates both. The CORE-06a desk review
    ([report](../verification/gpu-profile-desk-review-20261121.md)) fixes the numeric binding and
    a test keeps the catalog GPU type, worker profile and memory floor aligned. Open: the
    approved AMI build, template ID/version and one GPU run.
- [ ] **P22-B3 — Nebius adapter** (PROV-08). Compute API client: create with an idempotency key,
  list by labels, inspect, terminate, operation polling; an allocation-bound launch
  credential for enrollment, checked against the Nebius API; the worker boot image; public
  mutual-TLS ingress admitting only the gateways; L40S profile and prices. Acceptance
  locally: the recorded fake passes the conformance kit and the fault matrix; live: one
  approved CPU run, then one L40S run.
  - **NVIDIA artifacts pinned and toolkit install fixed, 2026-11-21** (ADR-113 update). With the
    user's permission: driver `NVIDIA-Linux-x86_64-575.57.08.run` (SHA-256 matches NVIDIA's
    published `.sha256sum`) and `nvidia-container-toolkit_1.18.0_rpm_x86_64.tar.gz` (matches the
    release digest), pinned in `infra/worker-ami/gpu/artifacts.json`. The tarball holds RPMs, so
    `provision.sh` now installs the four runtime packages with dnf instead of unpacking over `/`;
    checked against the real tarball. Tests keep the pins and profile versions in step and forbid
    the old unpack. Open: process-only AWS credentials and an approved frozen build packet for
    the AMI bake, then one L4/A10G run.
  - **Built, local, 2026-11-19** ([ADR-105](../adr/0105-nebius-adapter.md)). `pkg/provider/nebiusprov`
    on the official SDK with a service account key: create by allocation name with an
    allocation-derived idempotency key, typed refusals, project listing with ownership rechecked,
    managed boot disk from a pinned image, public address behind a gateway-only security group,
    allocation-bound launch credential checked against the Nebius API, worker ID from the
    metadata service, `--advertise-host verified` for 1:1 NAT (migration 0063 stores the route's
    reach). The recorded fake is an in-process gRPC server the real SDK calls; the adapter
    passes the kit and the identity check, and deliberately broken copies (no ownership check,
    no proof check) fail it. Wired as a catalog entry (`"provider": "nebius"`) and as the API's
    `nebius` verifier. Found on the way: the SDK retries "resource exhausted" with the same
    idempotency key. Open: the live CPU run, then L40S after B2.
  - **Worker boot image recipe, 2026-11-20** (`infra/worker-image-nebius/`). Ubuntu 24.04 from a
    pinned public base (`ubuntu24.04-driverless` for CPU, `ubuntu24.04-cuda12` for GPU): the
    verified agent, Docker with userns-remap, no-new-privileges and CDI, the pinned helper image
    and `worker-preflight`; GPU images add the pinned NVIDIA container toolkit, the `nvidia`
    runtime and a boot-time CDI regeneration unit (GPU UUIDs differ per VM). Tests: pins and
    no credential material, and a Docker simulated host (CPU and GPU, stubbed system tools)
    checking daemon config, order, CDI unit, cleanup and refusal of an unverified agent. Not
    built on Nebius (needs an approved run). This also covers the image half of P22-B2 for
    Nebius; the AWS g5/g6 profile stays open.
- [ ] **P22-B4 — Images and weights per placement.** At prepare, a revision's exact image
  digest and weight bundle are copied once to the placement's registry and storage (Nebius
  Container Registry and object storage for Nebius). Acceptance: a Nebius worker never uses
  AWS credentials; the digest it runs equals the revision's.
  - **Designed, 2026-11-20, not built** ([ADR-112](../adr/0112-placement-artifact-copies.md)).
    Preparation copies the verified bundle once per allowed catalog placement into a new
    `app_placement_artifacts` row (immutable digest, idempotent), and workers get a
    placement-scoped grant from that store, so a Nebius worker never holds an AWS endpoint or
    credential. Implement in this order: migration and record, `PlacementStore` interface plus a
    fake that rejects AWS inputs, Nebius S3-compatible adapter, grant routing, digest check
    before readiness.
  - **Store contract and immutable record built, 2026-11-20** (`0067_placement_artifacts.sql`,
    `placement_artifacts.go`). `PreparePlacementArtifacts` copies once per allowed placement,
    verifies an existing copy without copying again, refuses a changed digest for an immutable
    revision, and reports a placement with no store or a failed copy as missing (ineligible).
    `PlacementCopy` refuses an unprepared placement. Tests use a provider-bound fake that would
    reject another provider's target and any AWS identity. Open: call it from the preparation
    job, add the Nebius S3-compatible adapter, route worker grants by placement, and verify the
    digest the agent runs.
  - **S3-compatible bundle copy built, 2026-11-20** (`pkg/appartifact/placement_copy.go`,
    `pkg/directory/appdir/placement_bundle_store.go`). `ObjectStore.CopyBundle` reads exactly
    the source versions the completion receipt pins (a later overwrite cannot change what is
    copied), checks each file's SHA-256 across its parts, writes 16 MiB parts with a SHA-256
    content checksum, and publishes the placement's own receipt only after every file passed; a
    repeated copy only verifies. `BundlePlacementStore` (the `PlacementStore` for any
    S3-compatible placement, Nebius included) refuses another provider, an unpinned image and an
    artifact digest that differs from the manifest before touching either store. Tests use an
    in-process versioned S3 that records signing keys: the placement store sees only the
    placement key, the platform store never sees it, worker grants are signed by the placement
    host, a worker materializes the exact bytes from them, and altered bytes behind a pinned
    version leave no receipt. `SignDownload` left the interface: the placement's own
    `ObjectStore.DownloadGrants` signs worker grants. Open: image mirroring into the placement
    registry, calling it from the preparation job, routing worker grants by placement, the digest
    check before readiness, and the live Nebius run.
  - **Fleet copies before the first worker on a placement, 2026-11-20**
    (`fleet_placement_copy.go`, `cmd/sema-app/placement_artifacts.go`). The copy runs in the
    controller, which holds the catalog, rather than in the per-host preparation job (ADR-112
    amended). A catalog profile may carry `"artifacts": {endpoint, region, bucket,
    credentials_env}`; credentials come only from the process environment under that prefix,
    which must differ from the platform store's `SEMA_ARTIFACT_S3`, and the fleet refuses to
    start if a placement store lacks its own keys. Before allocating on such a placement the
    fleet checks for a recorded copy; without one it starts a single background copy (deduplicated
    per placement and revision, bounded at two hours) and treats the placement as unavailable, so
    the revision runs elsewhere or records the block "artifact copy to the placement is not ready".
    A failed copy is retried on a later pass and records nothing. Two controllers racing after a
    lease change keep one row if the identities match. Placements without a store behave as
    before. Tests: `TestPgFleetCopiesArtifactsBeforeTheFirstWorkerOnAPlacement`,
    `TestPgFleetKeepsAPlacementIneligibleWhenItsCopyFails`,
    `TestPgPlacementArtifactRecordToleratesASameIdentityRace`, and the catalog/credential tests in
    `cmd/sema-app/placement_artifacts_test.go`. Open: image mirroring, routing worker grants to
    the placement copy, the digest check before readiness, and the live Nebius run.
  - **Worker grants routed to the placement copy, 2026-11-20** (`0068_allocation_catalog_placement.sql`,
    `pkg/appapi/placement_grants.go`). Fleet allocations record their catalog placement
    (`catalog_placement`, distinct from the provider's own `placement`). The API reads the same
    catalog's `artifacts` blocks from `SEMA_ARTIFACT_PLACEMENT_CATALOG` (provider configs are not
    loaded) and signs a worker's grants from its placement's store when that placement has one:
    the copy must exist and name the worker's exact revision and artifact digest, otherwise the
    worker gets a conflict, never a platform URL. A recorded copy on a placement this API has no
    store for is refused rather than served from the platform; workers on placements without a
    store, and single-placement controllers, read the platform store as before. Tests:
    `TestWorkerArtifactStoreRoutesGrantsToThePlacementCopy` (eight routing cases),
    `TestEnablePlacementArtifactStoresRequiresObjectsAndALookup`, the allocation/copy lookup in
    `TestPgFleetCopiesArtifactsBeforeTheFirstWorkerOnAPlacement`, and
    `TestAPIPlacementArtifactStoresReadOnlyTheArtifactsBlocks`. Found on the way: 138fa07 had
    reformatted `apps/echo/server.py`, which must match `echo.json` byte for byte, so `pkg/agent`
    failed on HEAD; restored and excluded from `ruff format`. Open: image mirroring into the
    placement registry, the digest check before readiness, and the live Nebius run.
  - **Running image checked before readiness, 2026-11-20** (`0069_replica_running_image.sql`,
    `pkg/directory/appdir/running_image.go`). After the agent's own check that the created
    container's image matches the verified identity, it reports that image ID (new prepared-worker
    call `image_identity`) before asking for `ready`; a replica running an exact image that cannot
    name it never asks. The directory records it only for this epoch's own starting or recycling
    replica and only if it is the revision's config or manifest digest, and a trigger refuses every
    path into `ready` for a prepared worker unless the recorded image matches; entering
    `recycling` clears it, so each new container reports again. Because the placement copy
    records the same manifest digest, this also proves a placement worker runs the revision's
    image. Tests: `TestPgReadinessRequiresTheRevisionsRunningImage` (no report, foreign image,
    other epoch, manifest or config digest, recycle re-report, no report on a ready replica),
    `TestAgentReportsTheRunningImageBeforeReadiness`, the updated epoch readiness steps, and
    `TestEveryPreparedWorkerOperationIsRouted`, added after the first real-worker run found the
    new call unrouted (404, workers never became ready). Real MinIO/Docker/compiled-worker runs
    (`TestPgHostedArtifactUploadOnMinIO`, `TestPgDockerPreparedFleetRealWorkers`) pass through
    the local job wrapper with confirmed cleanup (jobs b4-digest-minio-1..5); the full race suite
    passes. Found on the way: `TestPgScopedSessionGrantsAcrossGateways` fails its compiled
    WebSocket load-burst check (the second session retries for capacity and succeeds instead of
    being refused) on untouched HEAD as well, so it predates this work; not fixed here. Local disk
    is at 99%, near MinIO's write threshold (one run got HTTP 507). Open: image mirroring into the
    placement registry and the live Nebius run.
  - **Image mirrored into the placement registry, 2026-11-20** (`pkg/imagemirror`,
    `0070_placement_image_ref.sql`). A catalog `artifacts` block may add `"registry":
    {repository, credentials_env}`; the controller then mirrors the revision's exact child
    manifest by digest into that repository with only `<prefix>_USERNAME/_PASSWORD` (its own
    prefix, distinct from the object store's and the platform's), reading the source with the
    host's Docker keychain; an image the placement already holds is only verified. The copy row
    records `image_ref` (pinned to `image_digest` by a CHECK). A worker's claim keeps the verified
    `ResolvedImage` and adds `pull_reference` = the mirror; `ValidateFor` requires the mirror to
    carry the verified manifest digest, the agent creates the container from `Pull()`, and the
    container and readiness checks still compare against the verified digests, so a mirror cannot
    change what runs. Tests: an in-memory OCI registry pair that records basic-auth users (the
    placement registry sees only its own user, the platform registry never sees it; tags and
    missing images refused; repeat mirror verifies only), the store's mirror checks, the claim's
    pull reference on PostgreSQL, the agent creating from the mirror on a fake Docker, catalog
    validation, and the full race suite. After freeing disk space (the Go build cache; MinIO had
    refused writes with HTTP 507 at 100% use), the real-worker MinIO runs pass again
    (`TestPgHostedArtifactUploadOnMinIO`, `TestPgDockerPreparedFleetRealWorkers`,
    `TestMinIOVersionedArtifactPreparation`; job b4-mirror-minio-2, cleanup confirmed). Open: worker pull credentials for a placement registry (Nebius
    instance service account), a real-registry run, and the live Nebius run; then B4 can close.
  - **Nebius workers pull the mirror with their VM token; copies on both clouds chosen,
    2026-11-20.** `agent.NebiusRegistryAuth` reads the attached service account's rotating token
    from `/mnt/cloud-metadata/token` at every pull and gives it only to `cr.<region>.nebius.cloud`
    hosts; `prepared-worker --identity nebius` installs it, and the agent's pull step
    (`agentPull`) pulls a placement mirror with it, refuses a mirror with another digest, and fails
    the start rather than pulling anonymously when the token is missing. Decision (user asked for
    the best long-term option): per-placement copies on both clouds, because cold start is the
    product, cross-cloud egress is paid per start, and private images must not need AWS
    credentials on Nebius; S3-direct stays as the fallback for a placement without an
    `artifacts` block. Copies are immutable and digest-keyed per revision, so they never need
    syncing; open: cleanup of retired revisions' copies and per-file reuse across revisions.
    Tests: `TestNebiusRegistryAuthUsesTheVMsRotatingToken`,
    `TestAgentPullUsesThePlacementCredentialForItsMirror`; full race suite with Docker tests and
    the real-worker MinIO runs (job b4-pull-minio-1) pass. Open for B4: the live Nebius run.
  - **Cleanup of retired revisions' copies, 2026-11-20** (`placement_copy_cleanup.go`,
    `0071_placement_copy_cleanup.sql`). A copy is deleted when its revision is neither active nor
    desired, no allocation of it is open or ended within the retention window (default 24 h, so a
    quick rollback reuses it), and the copy is older than that window. The row is marked
    `deleting_at` under the revision state's lock (a concurrent rollback either wins or waits),
    so it is unusable and not re-copied while the placement deletes it; a bundle or image another
    copy still names is kept; the row is removed only after the deletes succeed, and a failed
    delete is retried. `ObjectStore.DeleteBundle` removes the completion receipt first, then every
    object version under an exact release prefix; `imagemirror.Delete` removes the mirrored
    manifest by digest from the placement repository only. The fleet runs it in the background
    every 10 minutes, once at a time per placement. Tests: retirement rules (current revision,
    recent and open allocations, shared bundle and image, marked copy unusable and not re-copied,
    failed delete retried), the fleet's background run, versioned bundle deletion against the
    in-process S3, registry deletion against an in-memory registry, and the store's keep rules;
    full race suite with Docker tests and real-worker MinIO runs (job b4-cleanup-minio-1) pass.
    Open: per-file reuse across revisions, and the live Nebius run.
  - **Per-file reuse across revisions, 2026-11-20** (`pkg/appartifact/placement_blobs.go`). On a
    placement store each file now lives once per organization as a content-addressed blob,
    `release-artifacts/<org>/_blobs/<sha256>/<part>` (`_blobs` can never be an app name), with a
    blob receipt written after the whole file verified; bundle receipts carry `layout: "blobs"`
    and part keys are derived from each file's digest, never read from the receipt. A new revision
    reuses a published blob after checking every part version still exists with its exact size,
    so only changed files are copied. No reuse across organizations. Older copies keep the old
    layout and stay readable. Cleanup now deletes the blobs of a retired copy that no other copy
    of the same organization on the placement lists, after the bundle receipt; copy and cleanup on
    one placement are serialized in the fleet, so cleanup never deletes a blob a running copy has
    just reused. Tests: reuse within one organization (a one-file change writes 3 objects; each
    revision's worker reads its own bytes), a full copy for another organization, blob deletion,
    unshared-blob selection at cleanup, cleanup waiting for a running copy (fails without the
    lock), and a real-MinIO run of copy, reuse, signed blob downloads and versioned deletes
    (`TestMinIOPlacementCopyReusesBlobsAndDeletes`, job b4-reuse-minio-2); full race suite and
    the real-worker runs (job b4-reuse-minio-1) pass. Open: the live Nebius run; serializing copy
    and cleanup across controllers relies on one fenced controller per placement.
  - **Local MC-05 through MinIO, and a pending copy is not a placement block, 2026-11-22.** The
    local R6 fleet now gives its simulated Nebius placement a second versioned MinIO bucket and
    its own registry repository, so MC-05 exercises the same copy, grant routing and running-image
    checks as staging without Nebius. The rehearsal exposed two defects, both fixed: a copy still
    running was reported as a placement block, so a client waiting for slots failed MC-02 while
    the copy completed (only a failed copy now records a block, and a successful copy clears it);
    and the real-worker MinIO fixture did not apply migrations 0067/0068/0070/0071, so its new
    placement-copy read returned 503 (`TestPgDockerPreparedFleetRealWorkers`). Rehearsal
    `20261122-1250-531a`: MC-01..06 44/44 checks pass with teardown verified
    ([report](../verification/local-r6-rehearsal-20261122.md)). Local evidence only; the live
    Nebius run remains open.
- [x] **P22-B5 — Secret delivery** (CORE-02e). The control plane hands a revision's secrets
  to the enrolled worker over its authenticated channel, the same on every provider.
  Acceptance: secrets never touch disk unencrypted on the worker, never appear in logs, and a
  disabled version stops reaching new workers.
  - **Built earlier with the dedicated-worker path** (`3e1af21`), verified and marked here
    2026-11-20. `PreparedWorkerClient.RuntimeSecrets` calls the epoch-authenticated
    `POST /v1/agent/secrets`; `PreparedWorkerDirectory.ReplicaRuntimeSecrets` returns only the
    pinned, enabled versions of that starting replica's exact revision, organization and agent
    epoch, decrypted with the organization key. `runAgent` installs the source for prepared
    workers (and keeps the local rollout's own key path), and the agent seeds a `noexec,nosuid`
    tmpfs through the pinned helper, so no value reaches disk or Docker arguments/environment;
    secret-bearing containers disable output capture. A disabled version refuses the join/new
    epoch and no container starts; another replica, another epoch and a generic agent credential
    are refused. Tests: `TestPreparedWorker...` in `pkg/appapi/worker_readiness_test.go`
    (delivery to the starting replica, refusal for another replica, generic credential refusal,
    disabled-version block, container/secret inspection) and the local rollout suite. The
    organization key stands in for hosted KMS; KMS-backed keys and hosted proof remain under
    CORE-02e.

- [ ] **P22-B6 — Multi-placement scheduler: customers never choose a cloud** (user, 2026-11-19).
  The controller loads every catalog placement (for example AWS L4 and Nebius L40S) as a pool,
  keeps each pool's warm workers, and picks a placement for each new worker among those the
  revision allows, by declared price and observed supply; a capacity or quota refusal moves the
  request to the next placement. Acceptance: with two placements, a refusal on one starts the
  worker on the other with no customer action and one intent per worker; warm floors hold per
  pool; a revision limited to one provider never lands elsewhere.
  - **Built, local, 2026-11-20** ([ADR-106](../adr/0106-multi-placement-fleet.md)). `appdir.Fleet` and
    `RunFleet`: one allocator per catalog profile (own cluster, adapter, lease, cap); demand,
    app and revision limits counted across the fleet; each start goes to the cheapest allowed
    placement with room, a definite refusal cools that placement for two minutes and the same
    pass tries the next; idle workers retire from the dearest placement. The prepared scaling
    pass now runs through one scheduler interface, single or fleet, and the existing suite is
    unchanged. `--provider-profile a,b` starts a fleet; catalog entries may set
    `max_allocations`. PostgreSQL tests: cheapest first, capacity fallback in one pass,
    cooldown and return, per-placement caps, the app ceiling across placements (also when one
    placement is asked directly), a Nebius-only revision that never spills to AWS, retirement
    from the dearer placement. Open: price from measured supply and latency; per-cluster gauges
    in fleet mode; a live two-cloud run.
- [ ] **P22-B7 — HTTP-streaming apps and a non-voice model in R7** (user, 2026-11-22). R7 must
  show the base tier runs any model, not only ones that suit our transports. Finding: ADR-056
  promises WebSocket, WebRTC signalling **and HTTP streaming**, and `appspec` accepts
  `"protocol": "http_stream"`, but the gateway refuses it (`ErrUnsupportedProtocol`,
  `pkg/directory/appdir/gateway.go:146`), placement refuses it (`provider_capabilities.go:89`),
  and no worker, load client or harness code implements it. Plan 18 had deferred it ("separate
  later qualification"); spec validation accepting it was never reconciled. Most real servers
  stream over HTTP: LLM servers (vLLM, SGLang, TGI, Ollama with OpenAI-compatible SSE), TTS
  servers (Kokoro-FastAPI) and Triton's HTTP API. Proposed: build the HTTP-streaming
  pass-through (Plan 18 CORE-03f), then add a third R7 model that differs in engine, modality
  and transport: vLLM serving a small open LLM (about 1–2B parameters) streaming tokens over
  HTTP on the L40S. Until it is built, either refuse `http_stream` at deploy with a clear
  message or narrow the stated claim to WebSocket and WebRTC. The subsequent user review requests this gap and its build preparation in
  [the R6/R7 handoff](../context/HANDOFF_2026-11-22_R6_R7.md). Transport implementation
  and exact third-model/runtime pins remain open; no HTTP-stream qualification is claimed.
  - **Transport built, local, 2026-11-22** ([report](../verification/local-http-streaming-20261122.md)):
    the streaming request route (`/v1/apps/{app}/stream[/app-path]`) admits one request with
    the session machinery, proxies bytes opaquely with credentials stripped, meters usage
    from first byte to stream end, and bounds request, startup, idle and duration; the org
    spec parser, durable gateway and prepared placement accept `http_stream`; the worker
    ingress flushes incrementally; `sessionclient.StreamHTTP` is the grant-based client.
    Go acceptance under `-race` covers the local matrix (see the report). Open: the load
    generator's streaming mode, a localstack fixture workload, and the hosted vLLM/L40S
    acceptance with its separately approved bake and run.

### C — Operations and hygiene

- [x] **P22-C1 — Drain and replace a worker** from the CLI and the API (the console after its
  mockup), with audit. Acceptance: drain admits no new session and ends when the last one
  does; replace starts the new worker before draining the old.
  - **Built, local, 2026-11-20** ([ADR-110](../adr/0110-worker-drain-and-replace.md),
    [report](../verification/local-worker-drain-and-replace.md)). `POST
    /v1/orgs/{org}/workers/{id}/drain` reuses ADR-073's compact release mark with `deploy:write`
    and audit; `replace` records a pending row (migration 0066) that adds one to desired
    capacity, so the normal scaler starts the new worker, and a controller drains the old one
    only once a different admittable replica of the revision exists (the pending row is claimed
    atomically). `GET .../replacement` reads it back. CLI `app drain|replace --worker`; console
    Drain and Replace with a pending chip; demo serves the same. Tests: PostgreSQL drain with a
    held session and a spare slot refused, actor audit and viewer refusal; replace ordering
    (nothing drained before the new replica is ready, exactly one drain after), idempotency and
    read-back; API route and error mapping; CLI paths; demo transport. Open: whole-revision
    rolling replacement (deployment path), cancel/timeout for a replacement that cannot start,
    and the seeded-stack browser test.
- [x] **P22-C2 — Test hygiene.** A CI lane for the PostgreSQL, ClickHouse and Docker tests, and
  linters that run on the current Go version.
  - **Built, 2026-11-20** ([ADR-111](../adr/0111-ci-lane-real-stores.md),
    [report](../verification/ci-lane-real-stores.md)). The Go job runs PostgreSQL 16 and
    ClickHouse 24 service containers with health checks and exports the same variables local
    verification uses; it sets `SEMA_TEST_DOCKER=1` so the real container and recycle tests
    execute instead of skipping (the compiled-load fixture stays opt-in until its burst
    expectation is stable under capacity retries). A new console job installs from the
    lockfile on Node 22 and runs `tsc --noEmit`, `vitest run` and the bundle. A Go test now
    requires every `infra/migrations/*.sql` (except the three pre-directory engine migrations)
    to be in `defaultAppMigrations`, in order. golangci-lint and ruff stay at their pinned
    versions. Locally: the YAML parses; the full race suite with both stores, the Docker
    lifecycle tests and the console job commands pass. The repo-wide Go lint (65 findings) and
    ruff (117 findings, fixed again for the CI's 0.17 rules) were cleared at the call sites, and
    the zsh-only onboarding prompt test now skips on a host without zsh. The remote lane now
    passes `go-lint`, `python-ruff`, `wave2-integration`, `console` and `protobuf-lint`; the one
    red job is the coverage gate, a long-standing shortfall (several packages have been below the
    plan 08 floors since before Plan 22), plus the compiled-load fixture kept opt-in. Open:
    decide the coverage policy (write the missing tests or change the floor in its own ADR) and
    observe a green run; MinIO tests remain opt-in.

### D — Console screens (after the mockup is approved)

- [ ] **P22-D1 —** Build the approved screens in `console/` on A2–A5, with browser tests against
  a seeded local stack.
  - **Built on A2, A3 and A6, 2026-11-20** (mockup approved by the user the same day). Overview
    on `summary`, `series` and the live event stream (workers ready, sessions chart with 1h to
    7d windows, needs attention beside live activity, usage left to its own page); the app gains
    Sessions and Workers tabs with session and worker detail one click down (timelines, end
    session for admins); the app's Overview adds the chart and latest live sessions above its
    existing controls; Logs follows output live (follow and pause, stream, worker and text
    filters, dropped-line markers, a notice when collection is off, retention gaps) and resumes
    from the last event ID. Streams are read through the console's own transport, so cookies,
    the dev proxy and demo mode behave alike; charts never borrow another app's data. Workers
    show a region, never a cloud, and a unique short ID. Demo mode serves all of it, streams
    included. Tests: SSE parsing, event wording against the real end-reason codes, worker IDs,
    regions, the full console suite and the build; the live contract test now covers the new
    reads and the event stream. Checked in the browser in demo mode. Waiting on their backend:
    first reply and turn timing, GPU use and cold start by step (A4), spend (A5), Drain and
    Replace (C1). Open: running the live contract test against a seeded local stack.
  - **A4 screens added, 2026-11-20:** First reply KPI (median, 95th percentile, 6-hour trend),
    session Timing card, GPU use column and GPU KPIs; cold start by step still waits.
  - **Cold start and spend screens added, 2026-11-20:** Cold start card on the app Overview
    (24h/7d, step medians and p95, admittable p50) and on worker detail; spend tiles, cost by
    app and revision and the budget meter on Usage. Open: Drain and Replace (C1) and the
    seeded-stack browser tests.
  - **Drain and Replace added, 2026-11-20:** Worker detail offers Drain and Replace with
    confirmation, a pending-replacement chip and notice; demo mode drains, records and reads
    back. Open: the seeded-stack browser tests.

## Order

1. **A0** mockup (frontend, no code) → approval.
2. **A1** outbox and ClickHouse → **A2** read API → **A3** stream with **A6** live logs. In parallel: **B1** adapter
   contract, then **B3** Nebius adapter against its recorded fake, then **B6** the
   multi-placement scheduler.
3. **B2** GPU image and AWS profile; **A4** measurements; **A5** cost.
4. **B4** images and weights per placement; **B5** secrets; **C1** drain and replace.
5. **D1** console screens.
6. When the network allows and the user approves: one AWS GPU run, one Nebius CPU run, one
   Nebius L40S run, then the full journey.
7. **R7 (user, 2026-11-22; [R7 plan](22-r7-plan.md)):** Nebius L40S first, because the AWS
   us-east-1 G and VT quota is 0 (increase request `a524dafc3384493195e54fc4d3ba5637dXm80WC0`,
   0 → 8 vCPU, pending); the AWS half (B2 AMI bake, L4) follows when it is granted and the row
   stays partial until then. Fixtures: the GPU echo app (`apps/fixtures/gpu-echo`, built and
   tested with a fake CUDA library), Speaches (realtime WebSocket speech-to-text, pinned by
   digest, weights through B4) and, with **B7**, an HTTP-streaming LLM on vLLM. Order: one R7
   pack, a scripted Nebius L40S image from it, the `r7` harness row and GPU-01..04 checks with a
   simulated-GPU rehearsal, freeze, run.

## Later, not MVP

A Nebius-region edge (gateway and relay in `eu-north1`); automatic placement by price, supply
and latency; EC2 warm pools; more providers; capacity discovery (Plan 21 P21-6, INTEL-01).

## Open decisions

- **Which smaller open voice model** is the MVP fixture: it must fit a 24 GB L4/A10G and a
  48 GB L40S, start under two minutes, and be licensed for a demo. **R7 proposal (2026-11-22):**
  Speaches (faster-whisper speech-to-text over a realtime WebSocket), pinned
  `ghcr.io/speaches-ai/speaches@sha256:bd2ca473ada8cf2b4e0fd48cc4b5ba5622e42c55b6a2ddee4d03c5dfb7be9973`;
  its start time and licence are still to check.
- **B7:** build HTTP streaming for R7's third model, or run a third WebSocket model and narrow
  the "any model" claim to WebSocket and WebRTC.
- **ClickHouse in staging and production:** managed or one machine (at STAGE-01).
