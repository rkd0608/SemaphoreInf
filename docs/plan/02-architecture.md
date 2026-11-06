# 02 — System Architecture

## 1. Component & deployment view

```mermaid
flowchart TB
    subgraph CLIENT["Customer App"]
        APP[App / Browser / Agent]
        SDKPB["SemaphoreInf SDK (py / generated ts)"]
    end

    subgraph REGION["Region (MVP: one cloud, one region, one GPU type)"]
        subgraph GW["Gateway tier (stateless, N instances)"]
            G[sema-gateway: WS/WebRTC terminate, jitter, media-lead sampling, playback.ack, lease_epoch filter, bounded buffers]
        end

        subgraph CP["sema-cp — modular monolith (Go)"]
            AUTH[authn/z + quotas]
            DIR["session directory<br/>Postgres: sessions + lease ledger"]
            ADM[admission controller]
            PLAC[scheduler/placer — PURE CORE]
            FLEET[fleet inventory + health]
            METER[metering ingest]
            BILL[billing + price book]
            BRKR[capacity broker client]
        end

        subgraph NODE["GPU host (Slot A/B node)"]
            AG[sema-agent]
            RT1[sema-runner A]
            RT2[sema-runner B]
            ENG1["vLLM-Omni engine (sidecar)"]
            VRAM[(VRAM state)]
            NVME[(NVMe spill)]
        end

        STORE[(object store: snapshot manifests)]
        CH[(ClickHouse analytics)]
    end

    APP <--> SDKPB <--> G
    G <-->|gRPC control| CP
    CP -->|placement/lease ops| AG
    AG --> RT1
    RT1 --> ENG1
    ENG1 <--> VRAM <--> NVME
    NVME -->|manifest-last upload| STORE
    G <-->|media SRTP/WebRTC| APP
    G <-->|media + events| RT1
    RT1 -->|fenced metering ticks| G
    CP --> CH
    G --> CH
```

Notes:
- Only two binaries deploy outside the control plane; everything else is packages inside `sema-cp` (D1).
- **Sessions pin to one gateway** for their lifetime (consistent hash on `session_id`). Gateway crash ⇒ clients reconnect to any gateway ⇒ directory knows the rebinding. Gateways hold no authoritative state.
- All cross-binary transport is gRPC/protobuf; all client-facing events follow the OpenAI-Realtime-aligned wire + platform extensions (Q6).

## 2. Package layout & boundary rules (`sema-cp`)

```
/cmd/sema-cp           entrypoint wiring only
/pkg/protocol          generated protobuf + platform event registry
/pkg/directory         sessions, epoch ledger, lease sweeper  (ONLY DB accessor for session tables)
/pkg/admission         frontier model, reservation ledger, alpha policy
/pkg/placement         PURE placement logic: snapshot -> decisions (no I/O)
/pkg/fleet             agent heartbeats, inventory, capacity states
/pkg/metering          tick ingest, epoch validation, idempotent fold
/pkg/billing           price book, invoice views, credits
/pkg/auth              tenants, quotas, session creds
```

Rules (CI-enforced): dependencies flow transport→service→domain; only `directory` touches session tables;
`placement` must contain no I/O (pure core so simulated-fleet tests can evolve the scheduler).

## 3. Component contracts

| Component | Lang | Responsibility | Key contract |
|---|---|---|---|
| `protocol` (open) | protobuf | Session identity; envelope with `session_id, lease_epoch, seq, session_clock` on every message; platform events (`session.resumed`, `session.migrated`, `session.state_lost`, quota/error codes) | OpenAI-Realtime-aligned vocabulary; TS SDK generated |
| `sema-cp` (closed core) | Go | directory, admission, placement, fleet, metering, billing, auth | Ports-and-adapters; placement pure |
| `sema-gateway` | Go | WS/WebRTC termination, jitter, lead sampling, `playback.ack` ingestion, lease filtering, bounded per-session buffers, reconnect rebinding | Stateless; sessions pinned by consistent hash |
| `sema-agent` | Go | Runner supervision (containers/processes), state tiering, NVMe spill, snapshot upload/download, health & gray-failure watchdog, cordon/drain | Agent protocol: register/heartbeat/accept/runners-report |
| `sema-runner` | Python | Engine client + adapter host; checkpoint policy; self-fencing on lease loss; fenced metering ticks; playback ledger writes | Revive rule: refresh lease or fence-self |
| `adapters` + spec | Python + protobuf | Per-model: engine binding mode, capabilities, persistence knobs; conformance suite pass required | Capability-gated; never branch on model names |
| `sdk-py` / `sdk-ts` | Python / TS | `client.sessions.create(...)`; `session.send`; event streams; automatic resume with backoff + seq dedupe | At-least-once + fence + dedupe (no exactly-once promise) |
| `sema` CLI, `semaphore-console` | Go / TS | `sema deploy|benchmark|sessions tail`; hero screen = Session Economics | Config-driven deploy from YAML |

## 4. Deployment shapes (capability-driven)

| Shape | When | Packing | Blast radius / mitigation |
|---|---|---|---|
| **A: engine-native multi-session** | engine `supports_multi_session=true` | N sessions inside one engine process; engine owns in-process scheduling/coalescing/lease-eviction ("reject first") | One engine crash = up to its session cap ⇒ per-engine session cap + checkpoint-recover on crash |
| **B: process-per-session** | else, or isolation-required models | Our packer packs processes across hosts with `Σ M_reserved,i + M_model < α·M_GPU` | 1 session per runner; cleanest failure isolation |

Scheduler treats an engine as a **capacity container**: we decide *budget allocation across engines*,
not per-session memory, in Shape A. Shape A concentrates recall — durable checkpoint machinery applies
identically to both shapes (that's the point of the adapter boundary).

## 5. The two epochs and the clock (correctness spine — ADR-002)

| Name | Layer | Meaning | Minted by | Enforced by |
|---|---|---|---|---|
| `lease_epoch` | platform | Which runner *owns* the session (fencing token for output + metering) | Directory, CAS insert into append-only ledger | Gateway filter + runner self-fencing + metering validation |
| `turn_epoch` | engine | Barge-in / stale-work flush inside a live session | Engine | Engine-internal; relayed, never interpreted by platform |
| `session_clock` | platform | Monotonic per-session event time (ns since activation) + `seq` | Gateway | All downstream consumers (history, metering, dedupe) |

Why two epochs: reusing the engine's barge-in epoch for ownership fencing would let a barge-in bump
be misread as an ownership handback that the gateway accepts — the exact ghost-runner bug class we
must make structurally impossible. Naming separation + three-enforcer check = defense in depth.

**Playback ledger (ADR-011, differentiating):** every emitted chunk is recorded with
`(chunk_id, emitted_at_session_clock, byte_range)`; client `playback.ack` binds what the user actually
heard. On resume, engine context is rebuilt to the **committed (heard) range only**, and unplayed
remainders are explicitly cancelled. Directly answers the history-commit problem the vLLM-Omni RFC
left open.

## 6. Session state machine (platform-owned)

```
CREATED → RESERVED → ACTIVE ⇄ PAUSED (player-controlled)
   │          │      │  │
   │          │      │  └→ DRAINING (server; maintenance/cost) → CLOSED
   │          │      └───→ RECOVERING (post-transport-loss or runner-fail) → ACTIVE
   │          └──────────→ REJECTED (admission; retryable 409)
   └→ LOST (unrecoverable; reason-coded: state_unrecoverable | region_lost)
any → CLOSED (close or idle-TTL; grace per tenant policy, billed)
```

Invariants: every transition emits a reason-coded ledger event; `RESERVED` atomically creates
`lease_epoch` + admission budget in one transaction (ACTIVE ⇒ exactly one live epoch).

## 7. External API surfaces

| Surface | Role |
|---|---|
| `POST /v1/sessions` | Create logical session; capability negotiation; idempotency key |
| `WS /v1/realtime/{session}` | Ordered control/event channel (OpenAI-Realtime-aligned + platform events) |
| WebRTC peer connection | High-bandwidth media path |

## 8. Golden flows

**8.1 Create + run (happy path)**

```mermaid
sequenceDiagram
    participant A as App (SDK)
    participant G as Gateway
    participant C as sema-cp
    participant R as Runner
    participant E as Engine
    A->>G: POST /v1/sessions {model_rev, slo, memory_policy}
    G->>C: allocate
    C->>C: admission = frontier(model, measured reservations)
    C->>C: CAS: session + lease_epoch=1 + reserve budget (one tx)
    C-->>G: {session, runner=rt-a}
    G-->>A: 201 + ws creds
    A->>G: WS open + session.update
    G->>R: open(lease_epoch=1, codec)
    R->>E: engine session open (sidecar wire)
    E-->>R: session.capabilities
    R-->>G: session.created{capabilities}
    loop media/control loop
        A->>G: chunks (seq)
        G->>R: relay (lease_epoch=1, session_clock)
        R->>E: append / signal turn
        E-->>R: output (turn_epoch)
        R-->>G: output + fenced progress tick
        G-->>A: output (session_clock, seq)
        A->>G: playback.ack (offsets)
        G->>R: ledger update → history commit
    end
```

**8.2 Transport drop + client recovery**

```mermaid
sequenceDiagram
    participant A as App
    participant C as sema-cp
    participant G as Gateway
    participant R as Runner
    Note over A,G: WS/ICE drops mid-session
    A->>C: resume(sid, resume_token, last_seq)
    C->>C: CAS bump lease_epoch 1→2 (reason=client_resume)
    A->>G: reconnect + RESUME(sid, epoch=2, last_seq)
    G->>R: resume(lease_epoch=2)
    R->>R: playback ledger → commit heard range
    R->>E: rebind engine session (intact) OR restore checkpoint
    G-->>A: session.resumed{committed_range}
    Note over G: late epoch-1 traffic dropped + counted
```

**8.3 Runner crash + recovery**

```mermaid
sequenceDiagram
    participant AG as Agent
    participant C as sema-cp
    participant R2 as New Runner
    participant S as Object Storage
    Note over AG: runner A dies mid-session
    AG->>C: runner-down(sid)
    C->>C: place new runner (lease rules respected)
    C->>R2: activate(lease_epoch=n)
    R2->>S: latest valid manifest(sid)
    R2->>R2: verify (schema_version, CRC, state_epoch) → restore
    R2->>C: ready
    C-->>G: reroute → ACTIVE
    Note over C: no valid manifest ⇒ honest session.state_lost (reason-coded)
```

## 9. Durable data model (authoritative = Postgres, sync standby + witness)

```sql
sessions(id, tenant, model_revision, slo_profile, status, price_list_version, memory_policy, created_at)
session_epochs(session_id, lease_epoch, owner_agent, owner_runner, reason, leased_at, expires_at)  -- PK(session_id, lease_epoch), append-only
session_events(session_id, ts, kind, reason)                                                       -- transition audit
metering_ticks(session_id, lease_epoch, seq_range, kind, value, ts, gateway_id, sig)                -- idempotent fold keyed
model_profiles(model_id, engine_caps, persistence_caps, economics_caps, spec_version)              -- adapter contract (§10)
admission_frontier(model_id, gpu_sku, window, stats)                                               -- learned P(SLO miss)
gpu_inventory(agent_id, provider, gpu_sku, caps, health_state, heartbeat_ts)
providers(name, tier, module, limits)                                                              -- ADR-007 registry
```

Stores: Postgres = authority only; ClickHouse = analytics (spans, lead distributions, per-session economics rollups, TTL'd); object store = snapshot manifests + state (tenant-scoped, KMS-encrypted, manifest-last protocol). ClickHouse loss = analytics only; metering receipts recompute from the store.

## 10. Adapter ModelProfile spec (ADR-003 — the extension spine)

```yaml
ModelProfile:
  engine_capabilities:          # negotiated from engine (never model-name branching)
    supports_multi_session: bool
    supports_session_resume: bool
    supports_playback_ack: bool
    supports_barge_in: bool
    chunk_period_ms: int
  binding: sidecar | embedded   # ADR-006
  persistence:                  # OUR additions (what the upstream engine lacks)
    checkpointable: bool
    checkpoint_ms_p50/p95: int
    restore_ms_p50/p95: int
    max_state_bytes: int
    safe_checkpoint_bounds: [streaming | turn_boundary | pause_only]
    state_schema_version: int
    recompute_cost_ms: int      # cold-replay cost for resume-vs-cold compare
  policy:
    pause_capable: bool         # LEAD_HIGH pause; false ⇒ NOT packable
    memory_policies: [truncate, summarize, compress, offload, recompute]
  economics:
    m_fixed_bytes: int
    m_session_bytes_profile: p50/p95 (context_len, fps, ...)
```

## 11. Gateway / agent / runner protocol notes
- **Gateway:** O(1) epoch filter on every frame; bounded per-session buffers with drop order
  heartbeat < best-effort deltas < control-ack; ingress never blocked; reconnect storm caps per session/tenant.
- **Agent:** supervised runner processes (Shape B) or engine processes (Shape A); local VRAM→host→NVMe
  tiering; per-session IO caps; snapshot manifest-last upload; gray-failure watchdog (CPU iowait, ECC,
  `heartbeat_lost_s`) → suspicion tokens → cordon.
- **Runner:** no local trust — *revive ⇒ refresh lease ⇒ else fence-self, checkpoint, park*; emits
  fenced metering ticks; owns adapter checkpoint hooks per its ModelProfile.

## 12. Capacity broker + provider registry (ADR-007)

```yaml
# infra/providers.yaml — the ONLY place provider names appear
providers:
  runpod:    { tier: A, module: ./terraform/runpod,    max_nodes: 6,  purpose: dev+ci }
  lambda:    { tier: B, module: ./terraform/lambda,    max_nodes: 12, min_nodes: 4 }   # prod pool
  coreweave: { tier: C, module: ./terraform/coreweave, enabled: false }                  # stage 3
broker:
  join_timeout_s: 180
  health: { cpu_iowait_pct: 15, gpu_util_floor: 0.05, heartbeat_lost_s: 60 }
```

Interfaces: `LeaseNode(provider, gpu_sku, region) → NodeHandle` · `Release()` · `Reconcile()`.
Scheduler sees provider-neutral capability inventory only. Adding a provider = Terraform module + YAML.
MVP pools are disjoint (no mixed-runtime placement); Slot B = burst/DR target.

## 13. vLLM-Omni binding (ADR-006)

2026-11-04 amendment: [ADR-027](../adr/0027-experimental-engine-extension.md) permits user-authorized
experimental engine modifications, superseding the no-fork restriction below. Sidecar isolation and
immutable pins remain; [plan 09](09-engine-and-platform-scale.md) defines the staged engine/scale work.
- Consumed as dependency via documented surfaces ONLY: WS `/v1/realtime?duplex=1` wire (normative contract),
  Python `DuplexClient`/`DuplexOmni` API, per-model deploy YAMLs (`session_mode: duplex`).
- **Sidecar (default):** separate engine container/process; isolation + upgrade-by-image-bump + future
  engine replaceability (NIM/TensorRT/custom). **Embedded (exception):** per model, for shapes where the
  wire is clumsy (e.g., per-step tensor-inject patterns) using their typed Python API; conformance suite
  proves sidecar↔embedded parity at platform-visible behavior.
- No fork, no vendored source. Engine bug ⇒ upstream PR first; tiny marked patch in image layer second,
  dropped on merge. Engine versions pinned per adapter; bump = conformance run on GPU CI.
- We mirror the engine's OpenAI-Realtime event vocabulary outward; **capability negotiation rules**,
  capability flags only — never model names or version strings.

## 14. Observability placement
Session = OTel trace root (interactions, ingress/egress, model stages, checkpoint/resume/migration as
spans). Prometheus = fleet/infra only, **never per-session labels**. Per-session minutiae + economics
→ ClickHouse with TTL. Cardinality rule enforced in code review + alerting.

## 15. Security architecture
Tenant namespaces; TLS everywhere; per-session short-lived credentials (bound to session, not epoch —
epoch validated separately); KMS-encrypted snapshots per tenant; signed model images; container isolation
(no-priv, seccomp, per-model egress); audit logs; retention TTLs. MicroVM isolation upgrade path defined
post-Gate B. SOC 2 controls designed-in; certification deferred (01 §14).
