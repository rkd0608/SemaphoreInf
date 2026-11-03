# 07 — Assumptions, Risks, Open Decisions, Week-0 Checklist

## 1. Remaining open decisions (none blocks week-0 start)

| # | Question | Deadline | Default if unworked |
|---|---|---|---|
| OQ-1 | Primary model selection outcome | end of week 0 (Track A) | fallback swap: omni primary, world model = Gate-D stretch |
| OQ-2 | Provider final pick after quotes (Slot A/B) | end of week 0 (Track B) | RunPod A + Lambda B |
| OQ-3 | Price list v0 (managed usage + dedicated) | week 18 | $0.15/active-min + dedicated lines; revisit with Gate-B data |
| OQ-4 | Per-pilot SLO definitions (cadence/lead targets) | week 16, with partners | partner-defined, plus our harness workload baselines |
| OQ-5 | Console scope sign-off (Session Economics + sessions tail only) | week 14 | listed scope only |

## 2. Risk register (with objective triggers)

| ID | Risk | Trigger | Response |
|---|---|---|---|
| R1 (impl detail of 04) | No open world/AR video model vets | End of week 0 | Documented fallback swap; omni-first plan variant pre-drafted |
| R2 | Concurrency moat < 25% | Gate B fail | Stop infra build; reassess thesis (majority exit) |
| R3 | Adapter cost per model balloons | Gate D fail or > 2× estimate mid-Phase | Cap adapter breadth; consider narrower ICP-1-only wedge |
| R4 | Category absorbed by incumbents | Gate E pull weak despite B pass | Benchmark-led differentiation isn't enough alone: pivot pricing to dedicated-capacity + economics tooling |
| R5 | vLLM-Omni API velocity | ≥1 engine bump per adapter per month sustained | Deepen upstream contribution; move more logic into documented surfaces; pin longer per adapter |
| R6 | World-model demand niche (market risk, not tech) | ≤1 pilot signed by wk 20 despite product gated | Narrow GTM to omni agents; world model becomes research roadmap item |
| R7 | Pinning destroys utilization | Gate B SIMD-equivalent shows <25% | Same as R2; plus explore Shape-A-heavy models |
| R8 | Admission frontier underpredicts SLO-miss tails | >2 SLO incidents from overpack | α drop 0.8 → 0.7; front-load reservations |

## 3. Assumption registry

**Inherited from corpus (treated as ground truth; runtime claims verified 2026-11-03, market data not re-verified):**
2026 competitor landscape & pricing; vLLM-Omni capability claims; first customers are model developers; single-region MVP acceptable.

**Working assumptions (mine — all falsifiable):**

| # | Assumption | Verify how/when |
|---|---|---|
| A1 | Pilot customers accept no-media-storage (relay-only) at MVP | Track D interviews wk 0; confirm at OQ-4 |
| A2 | Weights obtainable from open releases or customer-supplied artifacts; licenses permit published benchmarks | Track A wk 0 |
| A3 | Customer model code runs in our containers initially (non-adversarial); microVM is post-Gate-B | Architectural note only; revisit if malicious-tenant incidents |
| A4 | Team profile ~6–8 eng (Go+Python; realtime networking specialist; GPU CI budget ≥ handful of H100 rentals) | Founder staffing plan |
| A5 | $4.50 → $5.625 COGS and 70% GM targets are planning inputs, not commitments | Provider quotes (Track B) recompute |
| A6 | Benchmark thresholds (cadence <1% p99, billing <0.1%) apply to agreed harness workloads, not arbitrary customer SLOs | OQ-4 |
| A7 | No company/vertical constraints from founder beyond stated (ICP-agnostic) | Confirmed Q2: no specific model |

## 4. Week-0 actionable checklist

**Track A — Model candidacy (owner: ML inference + GPU perf)**
- [ ] Enumerate candidate world/AR-video models; test A1 criteria (weights, license, engine path, ≥30-min stability, state inspectability)
- [ ] Validate MiniCPM-o 4.5 duplex profile on our first provider node (60-min soak script)
- [ ] Draft OQ-1 decision memo: primary/secondary + evidence

**Track B — Provider (owner: founder + platform eng)**
- [ ] Quote matrix: RunPod / Lambda / CoreWeave / Nebius per 04 §Track-B fields
- [ ] Sign Slot A (dev/CI) and Slot B (prod pool) within ≤$6k/mo cap
- [ ] Terraform join working; DCGM visible in our inventory

**Track C — Infra skeleton (owner: platform eng)**
- [ ] Monorepo `semaphoreinf/platform` bootstrap (package layout per 02 §2)
- [ ] CI: unit + property + sim layers; GPU runner attached; base images w/ pinned engine
- [ ] Postgres HA + ClickHouse + object store provisioned via Terraform
- [ ] `bench` skeleton: scenario runner + report format (05 §7 metrics)

**Track D — GTM pipeline (owner: founder)**
- [ ] 10 model-developer interviews booked (script §5)
- [ ] 2 design-partner candidates engaged with a concrete pilot hypothesis
- [ ] Weekly written intel: top-5 infra pains across interviews

## 5. Interview script (10 questions, condensed)
1. What realtime model(s) are you shipping, and what serving stack today?
2. Sessions per GPU / per node you currently serve; utilization estimate?
3. What breaks (reconnects? OOMs? SLO drift?) and how often?
4. Current 60-min session memory growth — measured or guessed?
5. Have you measured state checkpoint/restore capability? What worked?
6. Monthly realtime GPU spend; growth projection next 2 quarters?
7. Who builds/maintains WebRTC/session plumbing, and for how many eng-weeks?
8. What would a production session endpoint contract look like for you (SLAs, events, billing)?
9. What would make you switch providers or platforms — price, latency, or reliability?
10. Would you run a benchmark with us on your model (raw traces, co-published)?


