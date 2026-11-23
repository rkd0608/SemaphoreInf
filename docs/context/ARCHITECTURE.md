# Platform architecture, end to end

Grounded walkthrough of what is implemented (2026-11-23). Sources: `PRODUCT_VISION.md`,
`docs/adr/` and the code. Distinguish: what runs (code), what is proven
(`docs/verification/`, `dist/`), and what is pending (GPU qualification).

## The one-paragraph version

SemaphoreInf is the control plane and execution fabric for long-lived, stateful,
realtime AI sessions. A customer brings any realtime model as a **black-box container**
(ADR-056): image, start command, port, protocol, health check, GPU count,
sessions-per-replica. The platform owns session identity, admission, placement, warm
pools, recycle, metering and scaling. One Go binary (`cmd/sema-app`); subcommands are
the roles: `controller`, `gateway`, `prepared-worker`, `worker-relay`, `turn-relay`,
CLI, console.

## Components

| Piece | Code | Job |
|---|---|---|
| Gateway | `pkg/gateway` | Client edge. Validates upgrades, redeems one-use grants, admits sessions, pins each to one replica for its whole life; relays WebSocket / WebRTC / HTTP-stream. |
| Controller / Directory | `pkg/directory`, `pkg/directory/appdir` | Orgs, apps, revisions, specs, replicas, allocations, usage. Scaler (`scaler.go`, `scaler_prepared.go`) → placement (`fleet.go`, `pkg/placement`) → allocator (`allocator.go`). |
| PostgreSQL | `pkg/pgpool`, `infra/migrations` | Ownership authority. CAS leases/epochs fence stale owners (ADR-002); immutable allocation intents (`0031`); `app_usage` is billing truth. |
| Machine providers | `pkg/provider/{ec2prov,nebiusprov,dockerprov,execprov}` | One dedicated worker VM per allocation. Intent → launch → reconcile (page everything, adopt exact matches only, quarantine the rest) → confirmed cleanup. |
| Worker agent | `pkg/agent`, `prepared-worker` | Credential-free boot; in-memory key; challenge-response enrollment with provider-identity proof; epoch-bound credential; verifies the artifact bundle; supervises app containers (start/health/recycle/stop receipts). |
| Artifacts & images | `pkg/appartifact`, `pkg/imagemirror` | Digest-pinned OCI images; per-org file-artifact store (MinIO/S3), hard-linked by content hash. A revision may not scale until preparation is verified. |
| Secrets | `pkg/appsecret` | Pinned, enabled versions delivered through the epoch credential to read-only tmpfs. |
| TURN relay | `pkg/turnrelay` | WebRTC media path. |
| Telemetry | `pkg/telemetry`, `pkg/metrics` | Exactly-once usage (outbox → ClickHouse), Prometheus (`scale_decisions` etc.), cold-start/recycle ledgers (migrations 0035/0036). |

## Lifecycle

1. **Onboard** — OIDC (Auth0, PKCE) → org, members, scoped keys, fleet quotas
   (allocations, GPUs, hourly cost, create rate — enforced inside the allocation
   transaction).
2. **Deploy** — `image build/publish` pins the digest; the app spec names image, port,
   protocol, health, `gpu`, `sessions_per_replica`, `placement.providers`,
   `min_warm`/`max_replicas`, secrets, artifacts → immutable revision.
3. **Prepare** — artifacts downloaded and verified; `pending → preparing → prepared`.
   No allocation before preparation.
4. **Scale** — the scaler loop: demand = `min_warm` + held sessions + waiters, capped by
   `max_replicas`; placement picks the cheapest placement the spec allows with room
   (fleet, ADR-106); the allocator records the intent and the provider launches a
   dedicated worker. A warm start refused because the revision/app slot bound is fully
   held (dead or released worker pre-reconciliation) is counted as `ScaleReport.NoCapacity`
   and warned once per episode (2026-11-23, R7 starvation signal).
5. **Enroll** — worker boots from a pinned image/AMI, enrolls, verifies its bundle.
   Readiness is not self-declared: a **gateway probes the health path through the
   mutual-TLS route at the current generation** before the replica is admittable.
6. **Serve** — one-use grant → gateway admits → pins the session → mTLS to the exact
   replica generation. Transports: opaque WebSocket, WebRTC (ICE/UDP via TURN),
   HTTP streaming (usage from first byte). The session never moves; declared capacity is
   never exceeded.
7. **End & recycle** — typed end reasons settle exactly-once in `app_usage`; the replica
   is destroyed and recreated fresh (no container reuse), waits for the GPU/memory
   baseline, passes a fresh gateway probe, re-enters the warm pool.
8. **Scale down & teardown** — idle retirement after cooldown; stale workers get grace to
   confirm their own cleanup; provider children (volumes, interfaces, SGs) inventoried
   and confirmed gone. Runs report "teardown verified empty" from this machinery.

## R7's place

An R7 run (see `docs/plan/22-real-environment-run-matrix.md`, row 7) walks this spine on
real hardware: AWS Terraform hosts steps 1–3; a Nebius L40S fleet is steps 4–5 on GPU;
gpu-echo / gpu-speaches / gpu-http-llm exercise steps 6–7; gates GPU-01..04 check
preflight, real VRAM movement, recycle baselines and timing reconciliation (±25 ms,
ADR-107). The GPU path is the current qualification frontier.

## Proven vs pending

- Real, proven locally (PostgreSQL + Docker + race tests): org lifecycle, grants,
  admission, mTLS worker ingress, recycle, secrets, artifacts, rollout/rollback,
  quotas, allocator reconciliation.
- Real but young in staging: the AWS control plane has run full CPU suites (steady 30/30,
  HTTP streaming 6/6).
- Frontier: one enrolled L40S worker serving real models — the scale → enroll seam is
  where attempts keep failing; see `docs/verification/r7-no-capacity-signal-20261123.md`.
