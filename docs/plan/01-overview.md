# 01 — Overview: Thesis, Market, Economics, GTM, Team, OSS

## 1. Thesis
Persistent multimodal AI — workloads that continuously receive multimodal input, retain model/runtime
state across interactions, and must produce useful output under latency/continuity constraints — is a
distinct workload class that request/response inference infrastructure handles poorly. fal, Reactor,
Modal, the hyperscalers and the vLLM-Omni project all prove the workload is commercially real; none has
converged the control plane for it. SemaphoreInf builds the **control plane and execution fabric for
long-lived, stateful AI sessions**, optimized for **cost per successful session-minute**. Engines stay
replaceable; the durable assets are session placement, state lifecycle, and operating data.

Positioning guardrails — we are NOT:
"WebRTC for AI" · "vLLM for multimodal" · "serverless GPUs for world models" · a GPU reseller ·
a unified-API/dashboard veneer · an OpenAI-compatible-endpoint feature list.

## 2. What qualifies a workload (all four must exist)

| Property | Meaning | Why it changes infrastructure |
|---|---|---|
| Session persistence | Logical session outlives individual calls and transports | Scheduling becomes session-aware, not request-aware |
| Multimodality | Text/audio/video/images/actions in and out | Bandwidth, codecs, clocking, heterogeneous stages |
| Stateful execution | Reusing prior state materially changes latency/quality/cost | State placement becomes part of scheduling |
| Realtime constraint | Output valuable only within an SLO/cadence budget | p95/p99 cadence > average throughput |

## 3. Workload taxonomy and the chosen pair

| Workload | Persistence | Latency | State intensity | MVP role |
|---|---|---|---|---|
| Speech-to-speech assistant | High | ~human conversational | Medium | Crowded — not first |
| Realtime video avatar | High | subsecond–few s | High | Attractive (later) |
| **Interactive world model** | Very high | cadence-bound | Very high | **Primary (week-0 gated)** |
| **Full-duplex omni** | High | conversational | Medium | **Secondary (chosen: MiniCPM-o 4.5 → Qwen3-Omni)** |
| Streaming video transformation | High | frame-bound | Medium-high | Later |
| Robotics policy | High | control-loop strict | High | Future expansion only |
| Offline video / ordinary chat | Low | minutes / tokens | Low / mature | Not target |

Rationale: video forces persistent visual state (the economic wedge); omni forces full-duplex
conversation semantics (the breadth proof). Per vLLM-Omni RFC #3745, duplex and world models share one
session primitive — a single adapter substrate can prove Gate D.

## 4. ICP and anti-ICP
- **ICP-1:** model companies shipping realtime models who don't want to build global session infra.
- **ICP-2:** AI app companies whose product economics depend on realtime generated media.
- **ICP-3:** larger labs with multiple realtime model families wanting one control plane.
- **Anti-ICP:** teams consuming only closed realtime APIs (Gemini Live / OpenAI Realtime / Azure) —
  transport+session needs are already met by their providers.
- Purchase trigger chain: model release → demo popularity → API demand → serving economics pain →
  infra build starts. **Reach between events 3 and 4.**

## 5. Customer value hierarchy

| Priority | Value | Customer metric |
|---|---|---|
| 1 | More economically useful sessions/GPU | $ / successful session-minute |
| 2 | Production continuity | session survival & recovery |
| 3 | Predictable latency | p95/p99 lead, TTFO, interaction latency |
| 4 | Less infra engineering | engineering weeks removed |
| 5 | Global placement | RTT / region coverage |
| 6 | Model portability | time to onboard model N+1 |

## 6. The three proofs (everything else is secondary)
1. **≥25% more useful session-minutes/GPU** vs a dedicated-runner baseline at equal SLO/quality (Gate B).
2. **Sessions survive reconnects/faults without cold restart** where runtime permits (Gate C).
3. **Second model integrates in <5 engineer-days** through the conformance suite (Gate D).

## 7. Build / not-build in the 24 weeks
**Build:** session protocol+SDK; session directory (epochs/leases/fencing); state-aware placement
scheduler; admission controller; node agent + runner; runtime adapter (vLLM-Omni sidecar default);
checkpoint/restore machinery; gateway (WS/WebRTC, lead sampling, playback.ack); metering/billing;
telemetry + Session Economics console; bench/chaos harness; provider broker (config-driven).
**Not build:** GPU cloud or capacity ownership; KV-cache engine; WebRTC stack internals; engine fork;
multi-cloud scheduling; SOC 2 certification (architected-for only); HIPAA/FedRAMP promises; verticals
beyond the two chosen workloads; BYOC agents (spec'd only, D4).

## 8. Moat (compounding assets)

| Asset | Why it compounds | Commodity risk |
|---|---|---|
| Session packing optimizer | Production traces reveal per-model concurrency/frontier curves | Algorithms copyable — data is the barrier |
| Checkpoint/migration layer + adapter corpus | More integrations → reusable state adapters | Runtime projects may standardize (we contribute upstream to shape it) |
| Model × hardware performance corpus | Every deployment improves admission/placement decisions | Needs real volume |
| Global capacity/router network | Supplier diversity improves price and latency | Capital-intensive (deferred) |
| Open session protocol + SDK gravity | Apps integrate once; models/runtimes plug in | Requires adoption velocity (our leverage) |

Session-directory correctness + playback ledger = **trust assets** customers can feel; scheduler/frontier
corpus = the **economics asset** behind the ≥25% claim. Combined > any one alone.

## 9. North star and unit economics (planning inputs, not commitments)
- **North star: useful session-minutes / GPU-hour** at contracted SLO.
- COGS: $4.50/GPU-hr × 1.25 (direct infra/egress overhead) = **$5.625/GPU-hr**; 70% sellable utilization; target 70% infra GM.
- Required price per **active session-minute** at 70% GM:

| Concurrent sessions/GPU | Required $/active-min |
|---:|---:|
| 1 | 0.446 |
| 2 | 0.223 |
| 4 | 0.112 |
| 8 | 0.056 |

- **Consequence: concurrency IS the business.** At 1 session/GPU we are a thin GPU reseller; at 4, real pricing power exists. Market anchor: Reactor LingBot World at $0.198/min (reference only).
- Worked example (thought experiment, not forecast): 500 avg concurrent paid sessions @ $0.15/min ≈ **$3.24M/mo (~$38.9M ARR)** → ~125 GPUs at 4/GPU → ~$506k/mo COGS.
- KPIs: economic = successful session-minutes / GPU-$; developer = model-checkpoint → production-endpoint time; reliability = (sessions completed or recovered without restart) / (sessions started).

## 10. Pricing structure
- **Managed usage:** per active session-second + dedicated-capacity line items.
- **BYOC:** annual platform minimum + metered session orchestration (post-Gate B).
- **No seat pricing.** SLA credits for SLO-violating minutes issued as audit records, priced from the same metering ledger.

## 11. GTM
- Positioning ladder: bad ("persistent multimodal infrastructure") → better ("turn your realtime model into a production service without building the session runtime") → **best ("serve N× more realtime sessions per GPU while preserving your latency SLO")** — N comes from Gate B/Bench.
- **Launch = one public benchmark**: "How many concurrent realtime world-model sessions can one H100 reliably serve?" Published with: raw traces, exact model revision, failure modes, direct vLLM-Omni baseline, latency histograms, state memory, $/session-minute, harness source, full methodology. This is distribution, not marketing.
- Channels: GitHub model repos · HuggingFace releases · arXiv/model launches · direct technical outreach with a benchmark offer · OSS runtime community · GPU-provider partner referrals.

## 12. Team (first ~8)

| Role | Priority | Owns |
|---|---|---|
| Distributed systems lead | immediate | directory, leases, recovery |
| ML inference engineer | immediate | runtime adapters, memory, checkpoint |
| GPU performance engineer | immediate | profiling, concurrency frontier |
| Realtime networking engineer | immediate | gateway, WebRTC/WS, lead & backpressure |
| Backend/platform engineer | immediate | control plane, auth, metering/billing |
| DevEx / full-stack engineer | next | CLI, SDK, console |
| Founder / GTM technical seller | immediate | interviews, design partners |
| SRE / security engineer | after pilots | hardening, oncall |

Do NOT hire first: large frontend team, model research org, Kubernetes-ops team.

## 13. OSS strategy
- **Open (week 1):** protocol (`semaphore-session-protocol`), SDKs (py/ts), adapter spec + conformance suite, benchmark harness, model adapters for open models.
- **Closed:** scheduler/placement optimizer, fleet performance data, managed control plane, billing, cross-provider capacity optimization.
- **Upstream policy:** contribute persistence knobs, open-model adapters, and the playback-history-commit RFC to vLLM-Omni; never fork (ADR-006).

## 14. Security posture (MVP)
Tenant namespaces; TLS everywhere; short-lived per-session credentials; KMS-encrypted snapshots; signed model images; container isolation (no-priv + seccomp + per-model egress); audit logs; explicit retention TTLs. SOC 2 controls architected-for, certification deferred until pilots justify it; no HIPAA/FedRAMP promises. Customer code in our containers is treated as semi-adversarial; microVM isolation is a pre-planned post-Gate-B upgrade (ADR + trigger written down).
