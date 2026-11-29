# Plan 23 — Performance Benchmark Program

> Status: active (2026-11-25). This plan turns the platform's moat claim — "run any
> realtime model with ~zero lifecycle overhead" — into numbers a customer can compare
> against Modal / Replicate / Runpod / Baseten / Together / Fireworks / Groq (and
> ElevenLabs / Cartesia / LiveKit for realtime voice).
>
> Supersedes the ad-hoc R7/R8 latency observations. Distinct from the *qualification*
> work in `docs/agent-queue.md`: this is a comparative benchmark, not a pass/fail gate.

## 1. Why

Every latency number we held before this plan was polluted by a transatlantic test path
(operator Mac in US-East → AWS gateway us-east-1 → Nebius L40S in eu-north1 Finland);
zero measurements touched GPU compute (the echo fixture never uses the GPU, Speaches
produced 0 chunks, the vLLM LLM never started); sample sizes were n=3 / n=1. None of it
was a defensible number against a competitor.

## 2. The moat reframe (the whole strategy)

The platform's defensible moat is **orchestration overhead, not raw GPU inference.**
TTFT and tokens/s are mostly properties of the engine + model (vLLM + Qwen), which
competitors also use. What we uniquely sell: **run any realtime model from a container +
one app spec, and get session pinning, warm pools, passthrough proxying, session
isolation/recycle, and exact metering — for ~zero overhead.**

So every benchmark is a **delta against a raw same-GPU container**, never an absolute.
The competitive sentence: *"They sell a fast specific model. We sell 'run your model with
zero lifecycle tax.'"*

## 3. The anchor (what the platform does)

Using "Alice," a realtime voice assistant: a user connects → the platform **admits and
pins** the session to one worker → **passes bytes through** (opaque; no model-specific
code) → on hang-up **recycles** the container fresh + runs a **GPU-baseline check** →
**meters** exact session-minutes the whole time. The model-specific work lives entirely
in the customer's container (ADR-056).

## 4. Benchmark axes → one number each

| Axis | The number | Competitor to cite |
|---|---|---|
| Realtime latency overhead | Proxying overhead (platform-added ms over direct) | Cartesia, ElevenLabs, LiveKit |
| Model-serving overhead | TTFT + tokens/s, platform vs raw | Together, Fireworks, Groq |
| Cold start | intent → first output, by phase (weights-present vs weights-pulled) | Modal, Replicate, Baseten, Beam |
| Recycle / isolation | hang-up → next-admittable s | (unique to us) |
| Concurrency | max sessions/GPU before p99 cliffs | Modal, Runpod |
| Fault recovery | % sessions surviving a gateway restart | (already 37/40) |
| Economics | µUSD per session-minute, reconciled to invoice | LiveKit, ElevenLabs |

## 5. Competitor landscape (verified 2026)

- **Modal** — weights in a Volume or baked; loads at 1–2 GB/s (~1 s/GB); Memory Snapshots
  (CPU + GPU alpha) give 2–10× faster boots.
- **Replicate** — custom/private deploy 30–120 s cold start; public models near-zero
  (kept warm); caches Docker layers.
- **Runpod** — `VolumeCache` hydrates from a network volume; one-time cost per endpoint.
- **Baseten (BDN)** — three-tier cache (node NVMe → peer → origin), single-flight
  downloads, >2 GB/s, weights delivered before the container starts (off the GPU bill).
- **Beam** — GPU checkpoint-restore, up to 35× faster boot.
- **Together/Fireworks/Groq** — absolute TTFT/tokens-s on their own tuned models (we do
  not compete here on absolutes).

Common thread: everyone pays a one-time cache-miss, then a caching hierarchy makes the
Nth deploy cheap. The best (Baseten) move first-population off the GPU meter entirely.

## 6. Fairness rules (make numbers defensible)

1. In-region load client — a dedicated cloud instance, never the operator's Mac
   (location dominates; laptop hardware adds jitter).
2. Same GPU + same qualified image for the platform arm and the raw baseline arm, in
   the same run.
3. Pin everything — model image + revision + weight hash, driver, engine version, TP/PP,
   KV cache.
4. Nothing burstable (no t2/t3) in the load path; control plane on m6i/m5i.
5. n ≥ 30–100, report p50/p95/p99; never single samples.
6. Warm vs cold labeled separately; cold start reported as two numbers — weights present
   (cache hit) and weights pulled (cache miss).
7. One load harness drives both arms so measurement bias cancels.

## 7. Implementation

### Write (reuse the harness, add a benchmark mode)

Reuse: load client (`infra/localstack/workloads.py`, `concurrency.py`), suite runner +
evidence (`staging_suite.py`, `staging_target.py`), timing capture (`gpu_workers.py`),
pack freezer/launcher/ledger (`staging_freeze.py`, `r8_launch.py`, `run_bundle.py`,
`r7_authorization.py`), streaming transport (`cmd/sema-app`).

Build (small, targeted):
1. Benchmark mode (`--benchmark`) — distribution capture (n → p50/p95/p99 →
   `benchmark.json`), separate from qualification `result.json`.
2. Direct-vs-proxied comparator — replace the flawed `TIMING_ERROR_MS=25` GPU-04
   (client-vs-gateway on the same session) with same-worker direct vs through-gateway.
3. In-region client provisioning.
4. Model bake (Phase 2) — pre-load weights into the worker image so cold start isn't a
   22-min pull.

### Deploy & run (unchanged operator flow)

```
offline freeze (no cloud) → --approve-costs → USER launches (paid-run) → teardown verified empty → evidence report
```

### Platform optimizations (observed-first, then measured-first)

Already-observed — justify now: kill the 22-min runtime pull (the LLM `startup_timeout`
cause); in-region topology; non-burstable control plane; retire the GPU-04 25 ms check.

Measure-first — optimize only if the delta exceeds a threshold: proxying overhead >
~5 ms p50 → gateway relay (TCP_NODELAY, buffer coalescing, mTLS reuse); cold start >
competitor seconds → warm pool + persistent cache volume; recycle > ~1 s → tune
`baseline_wait_s`; TTFT/tokens-s overhead > 1% → verify the proxy isn't buffering.

### Cold-start decision (settled)

Bake the model for the *benchmark* (clean steady-state number), but build the persistent
**cache-volume path** (`pkg/directory/appdir/cache_volumes.go` wired across recycles) as
the real platform fix — matching Modal/Runpod/Baseten, making customers fast for free.
This is the axis where we currently trail (we pay the one-time cost per worker, they pay
it per model per region).

## 8. Sequencing

```
0. eu-north1 CPU probe — de-risk the measurement topology            [superseded, see §10]
1. Phase 1: direct-vs-proxied latency + cold start + recycle (echo)  [paid]
2. Phase 2: model bake + 2 fixture fixes → TTFT/tokens-s + STT tail  [paid]
3. Phase 3: right-sized control plane → saturation + fault + economics [human + paid]
```

## 9. Decisions made

- GPU/model for the first benchmark: L40S + Qwen2.5-0.5B, latency only — do not claim
  throughput until a model saturates the GPU.
- Client: in-region cloud instance, not the Mac.
- Cold start: two reported numbers (weights-present vs weights-pulled).
- Topology: Stockholm (AWS eu-north-1) for client + gateway, worker on Nebius eu-north1
  Finland — the gateway (not the client) is the dominant hop; region + instance types +
  vCPU budgets are now config-driven (`freeze-config` topology block).

## 10. Current status

**2026-11-29 continuation.** The latest paid measurements are
[Phase 2b](../verification/bench-phase2b-20261128.md). Paired warm LLM TTFT overhead reached
0.29 ms p50 and 10.2 ms p99, with 110 measured pairs at concurrency one. Recycle measured
10.5 seconds p50 for Echo and 65.4 seconds for the LLM. [Plan 28](28-deployment-recycle-economics.md)
coordinates the next delivery, recycle and economics work and one combined campaign covering
accumulated changes. Campaign implementation, exact pins, duration and paid approval remain open.

**2026-11-27 — Phase 2 measured** ([evidence](../verification/bench-phase2-20261127.md)). L40S,
Stockholm, in-region client, the same vLLM image, command, limits and weights on both arms.
- **TTFT:** p50 45.7 ms direct vs 107.9 ms through the platform. The overhead is p50 62 ms,
  p95 85 ms. It is undiagnosed: HTTP TTFT includes a per-request admission.
- **Tokens/s:** 111.7 vs 110.0, unchanged.
- **Echo recycle:** hang-up to admitted, p50 8.0 s.
- **vLLM recycle** (weights present): p50 61.3 s, and nearly constant, so suspect a fixed wait.
- **Deploy to ready:** 282 s and 268 s for vLLM, 164 s for echo.

Open: a per-hop TTFT breakdown, the cause of the constant ~61 s recycle, and an in-region
weights upload.

**2026-11-27 — Phase 2 prep started (offline)** ([evidence](../verification/bench-phase2-prep-20261127.md)).
The Phase 1 stack is torn down (user-verified). Speaches fixture fixed: the pinned 0.8.1 rejects
`turn_detection: null`, so it now sends a complete `TurnDetection` with `create_response=false`.
The GPU bake can pre-pull the pinned vLLM/Speaches runtime images (120 GiB disk) so the 11.5 GB
LLM pull no longer runs inside the 600 s startup limit. New `bench-recycle` lane: a
closed-loop `restart_after_session` load gives hang-up → admitted, n=30. Phase 1 echo never
recycled (`reuse`). Remaining Phase 1 items fold into the next paid launch. Still to build: a
direct HTTP arm in `pkg/loadtest`, a vLLM raw container, `bench-llm`, and the frozen bake and
campaign.

**2026-11-27 — Phase 1 overhead measured** ([evidence](../verification/bench-phase1-20261127.md)).
L40S, Stockholm, in-region client, one paired load (n=100 per arm, all ok, generator not bound):
matched-echo overhead p50 **2.6 ms**, p95 29.2 ms, p99 29.1 ms. Bimodal: 92% of pairs ≈ 2.5 ms,
7% carry a constant ≈ 30 ms step (cause unverified; suspected delayed-ACK/Nagle on one hop).
Still open in Phase 1: cold start as a distribution (one sample: deploy-to-ready 110.6 s) and
recycle. Phase 2 (weights bake + TTFT) and Phase 3 need fresh approvals.

### Earlier status (2026-11-25)

- **Step 0 (CPU probe) is superseded, not completed.** The packet
  (`dist/bench-probe-20261125/`) ran but the VM never booted: Nebius eu-north1
  `non-gpu.vcpu` is 0 and a project-level allowance does **not** override the tenant. The
  probe did answer the IAM question — the operator identity has permission; the blocker
  was quota, not IAM. RTT was never measured. Its de-risking purpose is met by the
  Stockholm pivot.
- **Stockholm prep is done:** config-driven topology committed (`453ed4e`), AWS EC2 vCPU
  quota raised to 32 (request `09bb9f4c…`, CASE_CLOSED), disk pruned ~14 GB, ledger
  allowance barrier removed (per-run approval remains the only cost gate).
- **Next step: build the benchmark campaign.** `r8_launch.py --freeze` refuses with
  "a frozen R8 packet already exists" — R8 is single-use and consumed. The benchmark needs
  its own campaign (a `bench` freeze with the direct-vs-proxied echo workload), then
  terraform apply (Stockholm), then the Phase 1 run.
- **2026-11-25: offline core landed.** `infra/localstack/benchmark.py` adds the
  direct-vs-proxied comparator and the `n >= 100` p50/p95/p99 collector (build items 1-2),
  with 6 tests and an evidence report (`docs/verification/benchmark-collector-20261125.md`).
  It has no production caller yet: the bench freeze launcher (`bench_launch.py`, modeled on
  `r8_launch.py`) that wires it into the suite and retires the flawed GPU-04 25 ms check is
  the next slice. The paid-run envelope and retained image for Phase 1 remain unpinned.
- **Launch prerequisites:** `aws login --profile w0-console`, Nebius federated sign-in,
  and `SEMA_LOCAL_AUTH0_SUBJECT` (the operator's Auth0 test user id) — the only
  user-held value the freeze needs that is not in the repo.

## 11. Open risks

- The in-region CPU probe may itself hit the same unclassified IAM denial if retried on
  Nebius — moot under Stockholm, but the controller-SA us-north1 question remains open.
- `cache_volumes.go` is partially designed but not confirmed wired into the live GPU
  worker path — one-file check before the Phase 2 bake-vs-cache choice.
- Replicate's 30–120 s figure is community-reported, not an SLA — quote ranges,
  re-measure our own.
