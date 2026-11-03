# 04 — Roadmap: Week-0 Sprint, 24-Week Build, Gates, Budget, Launch

## 1. Philosophy
- **Evidence-based plan.** Every phase exits on a measured gate, not a feeling; evidence comes from the bench harness (05 §7).
- **Gates are kill-switches** with pre-agreed fail actions (§4). No heroic patching of a failed gate.
- **Week-0 de-risks the two largest unknowns** (primary model candidacy, provider terms) *before* week 1 spends real money.

## 2. Phase 0 — Validation sprint (weeks −2..0)

| Track | Work | Exit criteria |
|---|---|---|
| **A: Model candidacy** | Validate in order: (A1) any open AR-video/world model already served on the vLLM-Omni world-model path (#1987); (A2) Oasis-class open weights via custom adapter; (A3) LingBot-class or other open realtime video AR model; (A4) fallback = swap primary/secondary (documented). Secondary pin regardless: MiniCPM-o 4.5 (default duplex profile); Qwen3-Omni as stretch | Primary + secondary chosen; per-model VRAM/state profiles sketched; candidate risks logged (07 §3). Criteria per candidate: weights obtainable + permissive for published benchmarks; ≥30-min stable run; engine path exists (native duplex/world or vendorable adapter); state inspectable for checkpoint hooks; VRAM profile measurable |
| **B: Provider** | Quote matrix RunPod / Lambda / CoreWeave / Nebius: $/hr (SXM), availability window, NVMe class+throughput, termination tolerance, K8s join, region egress latency, DCGM, SLA terms | Slots A+B contracted. Budget cap through week 12: ≤ ~$6k/mo fleet rent |
| **C: Infra skeleton** | Monorepo bootstrap (`semaphoreinf/platform`), CI incl. GPU runners, base images w/ pinned engine, Terraform slots A/B, Postgres HA + ClickHouse + object store, `bench` skeleton | "Hello-session" end-to-end through a provider host into our CI |
| **D: GTM pipeline** | 10 model-developer interviews scheduled; 2 design-partner candidates engaged; script from 07 §5 | Interview notes + a written top-5 infrastructure-pain summary per interview |

## 3. Build phases (weeks 1–24)

| Phase | Weeks | Build | Evidence |
|---|---|---|---|
| 1 Foundation | 1–4 | protocol v0 · runner skeleton · vLLM-Omni omni adapter (sidecar) · SDK stub · single-session E2E on 2 Slot-A GPUs · corpus experiments 1–3 (60-min run; memory growth; kill-transport) | Memory growth curves, cadence/lead histograms, harness v0 → **Gate A** |
| 2 Persistence | 5–8 | directory + `lease_epoch` + sweeps · gateway resume path · metering v0 (fenced ticks) · checkpoint manifest-last · experiments 4–5 (kill-runner; backpressure prototype) · provider broker wiring Slot B | Reconnect w/o model restart (where engine supports); first billing invariants green |
| 3 Economics | 9–12 | admission + packer (α=0.8; measured p95 reservations) · chaos suite ~40% automated · billing property tests | **Gate B run**: dedicated-runner vs packed at equal SLO/quality |
| 4 Backpressure + 2nd model | 13–16 | lead hysteresis (3 states) · SLO-aware shed/reject · MiniCPM-o 4.5 adapter via conformance suite · playback ledger + history-commit | **Gate C** (resume w/o cold start for ≥1 arch; honest `state_lost` otherwise); OQ-4 pilot SLO definitions started |
| 5 Fleet ops | 17–20 | node-agent ops (drain/cordon/roll) · recovery playbooks · multi-node placement · world-model adapter (or documented swap from Track A) · deterministic recovery tests pass | **Gate D** (2nd model <5 eng-days, forced through suite) |
| 6 Production | 21–24 | two design-partner pilots · Session Economics console v1 · public benchmark run + assets | **Gate E** (≥2 committed/paid pilots) |

## 4. Gates and pre-agreed fail actions

| Gate | Week | Pass criteria | On fail |
|---|---|---|---|
| **A** | 4 | One chosen realtime model runs persistently ≥60 min with stable memory + SLO telemetry through our stack | Runtime architecture premature: re-scope adapter strategy; re-validate candidacy on runner-up model before week 6 |
| **B** | 12 | ≥25% improvement in useful session-minutes/GPU vs (a) dedicated runner AND (b) naive α-best-effort packing — same hardware, equal quality/SLO | **Do not build scheduler-heavy multi-cloud.** Reassess thesis per corpus kill criterion (majority exit). |
| **C** | 16 | Disconnected session resumes w/o full cold start for ≥1 model architecture; restore cost modeled and honored (`restore_cost vs cold_start` compare confirmed) | Persistence is marketing: downgrade continuity promise to engine-resident-only; re-price accordingly |
| **D** | 20 | Second model integrates <5 engineer-days *through the conformance suite* | Platform = bespoke consulting: cap adapter breadth, re-price services, or stop |
| **E** | 24 | ≥2 design partners route production-like traffic or sign paid pilots | Market timing: keep OSS assets + community benchmark cadence; go back to interviews before resuming infra build |

## 5. Corpus experiments 1–8 → plan mapping

| # | Experiment | Phase | Output |
|---|---|---|---|
| 1 | 60-min direct vLLM-Omni real-world-model run | P1 | memory growth, lead distribution, state representation |
| 2 | Concurrency curve (1/2/4/8 sess per GPU, quality held) | P3 | raw frontier input; Gate B denominator |
| 3 | Kill transport mid-session | P1–2 | resume-state requirement definition |
| 4 | Kill runner mid-session | P2 | checkpoint/restore cost; uncheckpointable-state list |
| 5 | Media-lead backpressure implementation | P4 | GPU-waste vs responsiveness trade data |
| 6 | Same abstraction on full-duplex omni model | P4 | generalization proof (Gate C+D) |
| 7 | 10 model-developer interviews | P0 Track D | pain + spend + architecture intel |
| 8 | 2 design partners before multi-cloud scheduling | P6 / Gate E | market pull signal |

## 6. Fleet & budget ramp (rent-only planning numbers, H100 SXM $2.39–4.50/hr)

| Stage | Weeks | Fleet (Slot) | Est. $ / month |
|---|---|---|---|
| 0 | −2..0 | 0 → 2 dev (A) | ~0.7k |
| 1 | 1–4 | 2 dev (A) | ~1.5k |
| 2 | 5–12 | 2–6 dev (A) + 4 prod (B) | ~3k–6k |
| 3 | 13–24 | 6–12 (B) + burst (A) | ~8k–16k (+pilot credits) |

## 7. Launch checklist (public benchmark assets)
raw traces · exact model revision · failure-mode catalog · direct vLLM-Omni baseline · latency histograms · state memory · $/session-minute · harness source · methodology + reproducible config. Publish only on models whose licenses permit it (Track A criterion).

## 8. Pilot qualification (need ≥1)
meaningful existing realtime GPU spend · building own session infra · session reliability blocking launch · concurrency economics mattering now. **No demo-API tourists.**

## 9. Post-week-24 decision tree
- B pass ∧ E pass → scale plan v2 (multi-region, BYOC, provider-C contracts, second GPU type) — new planning artifact.
- B fail → stop infrastructure build; reassess thesis (corpus kill criterion).
- C fail → downgrade continuity promise to engine-resident only; re-price; or pivot.
- D fail → adapter breadth is consulting: cap scope, re-price, or stop.
- E fail → keep OSS assets + benchmark cadence; return to interview funnel; revisit in 1 quarter.

## 10. Weekly self-check protocol (how we know we are moving *forward*)
1. Monday gate snapshot: metrics pulled from bench harness against current phase exit criteria.
2. ADR deltas: any decision change this week → ADR edited first (03 §5).
3. Perf budget deltas: tracked budget regressions >10% = blocker (05 §6).
4. Provider-cost variance vs 04 §6 plan.
5. Interview funnel: new interviews this week; top-5 pain patterns updated.
