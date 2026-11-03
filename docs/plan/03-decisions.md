# 03 — Locked Decisions, ADR Index, Naming

*All decisions below are concluded. Anything genuinely open is tracked in 07 §1 with a decision deadline.*

## 1. Founder-locked answers (2026-11-03)

| # | Question | Answer |
|---|---|---|
| Q1 | MVP scope reductions (single cloud/region/GPU type; no BYOC in MVP; no media storage) | **Accept** |
| Q2 | Primary target model | **No specific model in mind** → week-0 validation task with documented fallback |
| Q3 | Secondary model pin | **Agent's call, extendable by design** → MiniCPM-o 4.5 first (default duplex profile), Qwen3-Omni second; both gated by adapter capability contract |
| Q4 | Provider | **Config-driven independence** (capacity broker + provider registry). Start: RunPod (Slot A: dev/burst) + Lambda Labs (Slot B: prod pool). CoreWeave = Stage-3 contract option |
| Q5 | OSS timing | **Open-source from week 1** |
| Q6 | Protocol naming | **OpenAI-Realtime-aligned** vocabulary + platform extension events |
| Q7 | Org/product name | **SemaphoreInf** |

## 2. Architecture & scope decisions

| ID | Decision | Rationale (one line) |
|---|---|---|
| D1 | **Modular monolith first** — one Go control-plane binary (`sema-cp`); gateway + agent/runner the only initially separate deployables | The correctness core (directory/leases) must not be taxed by distributed transactions during weeks 1–12; later extraction is mechanical if package boundaries hold (CI-enforced). |
| D2 | **Single cloud, single region, single GPU type** for MVP (H100-class) | The admission frontier must be learned per (model, GPU, transport) tuple; variance slows learning. Second provider = burst/DR, never mixed-runtime. |
| D3 | **No user media ever stored** | Media relayed E2E; only telemetry, control events, and encrypted state snapshots stored. Aligns with honest "region loss ⇒ session lost". |
| D4 | **BYOC deferred past Gate B** | Node-trust/inventory/upgrade problems are orthogonal to the moat; spec exists in adapter profile from day one. |
| D5 | **Directory = Postgres; epochs via CAS insert; leases via heartbeats + sweep** | Correct, boring, auditable; volume trivial (one bump per resume). No novel infra in the authority layer. |
| D6 | **Metering = append-only, epoch-fenced, idempotent aggregation** | <0.1% billing error by construction, not by reconciliation heroics; property-tested invariant. |
| D7 | **Conservative admission, then learned** | α=0.80 GPU-memory budget; reservation = measured p95 of the model's `M_session(t)`; pack only on measured reservations; logistic frontier re-fits α per model. Overpacking without data violates the no-silent-degradation principle. |
| D8 | **Backpressure = media-lead hysteresis (3 states)** | LEAD_HIGH → pause generation if `pause_capable`; NOMINAL; UNDERRUN → bounded burst-ahead. Non-pausable models are not packable; their waste is a counted economics signal. |
| D9 | **Session-centric observability** | Session = OTel trace root; per-session minutiae → ClickHouse with TTL; Prometheus fleet/infra only, never per-session labels. |
| D10 | **OSS from week 1**: protocol, SDKs, adapter spec, bench harness, model adapters (open models); closed: scheduler, fleet data, billing | Developer trust compounds; the durable moat is placement/admission data, not the interface. |
| D11 | **Engine binding (vLLM-Omni)** | Consumed as a dependency via documented surfaces only (WS `/v1/realtime?duplex=1` wire, Python `DuplexClient`/`DuplexOmni`, deploy YAMLs). No fork, no vendored source. Sidecar mode default; embedded Python API per model as exception. ADR-006. |
| D12 | **Provider strategy** | Capacity broker + provider registry keeps procurement a config decision. Slots: A=RunPod (dev/burst), B=Lambda (prod pool), C=CoreWeave (post-pilot contract). |
| D13 | **Two-layer epoch model** | `lease_epoch` (platform, ownership fencing) strictly separate from `turn_epoch` (engine barge-in semantics). Ghost-writer class becomes structurally impossible, not merely unlikely. |
| D14 | **Rust: none in the 24-week plan, with objective triggers (ADR-005)** | Our microseconds live in engine + network, not our glue; correctness-iteration speed dominates weeks 1–12; gateway architected for a bounded swap path if triggers fire. |

## 3. ADR index (write the ADR the day the decision executes)

| ADR | Title | Status |
|---|---|---|
| 001 | Modular monolith control plane with CI-enforced package boundaries | Accepted |
| 002 | Two-layer epochs (`lease_epoch` vs `turn_epoch`) + gateway-assigned `session_clock` | Accepted |
| 003 | Adapter spec = strict superset of engine capability schema + persistence knobs | Accepted |
| 004 | Conservative-then-learned admission (α=0.80; measured p95 reservations; logistic frontier) | Accepted |
| 005 | No Rust in the 24-week plan; three objective triggers for narrow Rust components | Accepted |
| 006 | vLLM-Omni binding contract: supported surfaces only, no fork, pinned engine images, conformance-suite upgrade gate, tiny marked patches pending upstream merge | Accepted |
| 007 | Provider independence via capacity broker + provider registry (procurement = config) | Accepted |
| 008 | No user-media storage in MVP (relay-only) | Accepted |
| 009 | OSS scope and boundaries (what ships open from week 1) | Accepted |
| 010 | Metering: append-only, epoch-fenced, idempotent fold; price grandfathering at session start | Accepted |
| 011 | Playback ledger & history-commit (resume context = committed/heard content only) — differentiating feature | Accepted |
| 012 | Fault-tolerance doctrine: fence everywhere, idempotent everywhere, bounded blast radius, fail-fast-with-reason, gray-failure watchdog | Accepted |

## 4. Naming

| Thing | Name |
|---|---|
| Org | `semaphoreinf` |
| Monorepo | `semaphoreinf/platform` |
| Control plane binary | `sema-cp` |
| Gateway / agent / runner binaries | `sema-gateway` / `sema-agent` / `sema-runner` |
| CLI | `sema` (`sema deploy`, `sema benchmark`, `sema sessions tail`) |
| Wire protocol | `semaphore-session-protocol` v0.x |
| Console | `semaphore-console` (Session Economics screen = hero) |
| Engine dependency | vLLM-Omni, pinned per adapter (ADR-006) |

## 5. Decision hygiene rules

1. Changing any D/ADR requires an edited ADR **before** the code lands, plus (if externally visible) a protocol version bump.
2. The two decisions most likely to flip — Rust (ADR-005) and provider mix (ADR-007) — have pre-agreed objective triggers, so flips are cheap and planned rather than rewrites.
3. Anything not on this page is implementation detail and may move freely without ceremony.
