# Plan 24: faster session setup and recycle (from the Phase 1/2 data)

**2026-11-29 continuation.** Phase 2b supersedes the initial latency and recycle hypotheses
below. [Plan 28](28-deployment-recycle-economics.md) now coordinates general artifact delivery,
common cleanup, cost-versus-waiting experiments and the next combined paid campaign. Checkpoint
and reset research follow that first implementation.
[Phase 2b results](../verification/bench-phase2b-20261128.md).

Status: **in progress** (2026-11-27). A1 and the code half of B1 are built locally ([evidence](../verification/plan24-a1-b1-instrumentation-20261127.md)). B2 is built locally with a provisional 64 MiB tolerance plus a compute-process check ([evidence](../verification/plan24-b2-baseline-tolerance-20261127.md)); the tolerance is not yet sized from a measured sample. A3 is built locally: pooled, warmed gateway-to-worker connections per epoch identity, no TLS session cache (it bypassed epoch rotation), and a 250 ms path-probe tick ([evidence](../verification/plan24-a3-ingress-pool-20261127.md)). A4 is built locally: a warm granted admission takes 6 round trips instead of 19, through a serving-spec cache, no redundant waiter delete, and a pipelined admit transaction with the same statements and locks ([evidence](../verification/plan24-a4-admission-roundtrips-20261127.md)). The remaining admission work (one round trip, safe under production pressure) moved to [plan 25](./25-production-admission.md). A2's design is accepted ([ADR-117](../adr/0117-worker-local-serving-check.md), 2026-11-27, with a staleness watchdog and a failure section) and built locally behind `--serving-check=local|directory`, default `directory` ([evidence](../verification/plan24-a2-local-serving-set-20261127.md)); the bench A/B is next: a worker-local serving set instead of the per-request control-plane call, and no signed ticket for now. Nothing else is built yet. Offline and local work comes
first; a paid confirmation run needs the user's fresh, explicit approval.

Study input: [24a, LiveKit and Pipecat](./24a-oss-study-livekit-pipecat.md) (adjusts A1-A4, B4, B5 and the Phase 3 workload).

Inputs: [Phase 1](../verification/bench-phase1-20261127.md),
[Phase 2](../verification/bench-phase2-20261127.md), plan [23](./23-performance-benchmark.md).

## 1. What the data says

Three numbers matter:

| Measure | Now | Why it matters |
| --- | --- | --- |
| TTFT added by the platform (HTTP stream, new session per request) | p50 62 ms, p95 85 ms | Direct is 45.7 ms, so the platform more than doubles time-to-first-token |
| First-message step on a new WebSocket session | 7% of sessions pay about +30 ms | Steady-state relaying is fine: 2.6 ms p50 |
| vLLM recycle (hang-up → next session admitted) | 61.3 s, very narrow spread | 1–3 minute voice sessions would leave the GPU idle for 30–50% of the time |
| Echo recycle | 8.0 s | Platform floor for any app |

Streaming throughput is not the problem (tokens/s 111.7 direct vs 110.0 platform). **All of
the latency cost is in setting up a session; none is in relaying it.**

## 2. Where the 62 ms goes (reconstructed from code + metrics)

Both load-client arms open a fresh TCP+TLS connection for every request
(`pkg/loadtest/run.go` streamDial clones the transport and closes it). So the direct arm pays
its own handshakes to Finland, and the comparison is fair. On the platform arm, the gateway's
critical path for one HTTP-stream request (`pkg/gateway/app_stream.go` serveStream) is:

| Step | Code | Estimated cost | Evidence |
| --- | --- | --- | --- |
| Client → ALB → gateway (in-region TLS) | ALB | ~2–5 ms | ALB TargetResponseTime |
| **Admission**: grant lookup, serving-app read, admit transaction, waiter cleanup | `appdir/gateway.go` acquireMember, `sessions.go` admit | **~25 ms** (p50 25.5) | `semaphore_gateway_admission_seconds` |
| BeginUpstream fence: one transaction (live check + UPDATE) | `sessions.go` beginUpstream | ~2–4 ms | 3–4 RDS round trips |
| **New mTLS connection gateway → worker** (new `http.Transport` per session, closed after) | `app_stream.go:261-267`, `app_proxy.go:838` | 2 RTT Stockholm↔Finland, plus client-cert signing | paid by direct too, but direct has no extra hop |
| **Worker ingress calls back to the control plane on every request** (`Serving` → `Replicas` RPC Finland → Stockholm API → RDS) | `cmd/sema-app/prepared_worker.go:168`, `appapi/worker_readiness.go:238` | **~1 RTT + API + DB ≈ 12–20 ms** | `upstream_upgrade` p50 68 ms vs direct 45.7 ms |
| Upstream request → vLLM prefill → headers | same as direct | — | — |

Adding up admission (~25) + Serving RPC (~15) + fence (~3) + ALB hop (~3) + mTLS extras gives
roughly 50–60 ms, close to the 62 ms measured. The histograms are bucketed, so **this is an
estimate, not a measurement**. Step A1 replaces it with real per-stage timings.

**Phase 1's 30 ms step fits the same picture.** The slow sessions were slow at setup
(`upstream_upgrade` tail), not per message. The leading suspect is the worker's per-request
`Serving` call sometimes opening a new TLS connection to the API, which costs about 2 extra
RTT ≈ 20–30 ms. Unverified.

## 3. What the 61 s recycle could be (not yet diagnosed)

The recycle path (`pkg/agent/app_replica.go` recycle → `engine_restart.go` restart) is: verify
the artifact bundle (re-hash ~1 GB of weights) → docker stop (5 s grace, `--init` is set) →
**awaitBaseline** (poll nvidia-smi until memory ≤ baseline + `BaselineToleranceMiB`, up to
60 s) → rm/create/start a new container → health poll → readiness reported → the gateway's
100 ms admission retry admits.

Facts found:
- The fixture runs vLLM with `--enforce-eager` (`infra/validation/llm_fixture.py`), so there's
  no CUDA-graph capture or torch.compile. That rules out compile caches as the cause.
- `BaselineToleranceMiB` is never set, so it is **0 MiB**. Any leftover driver memory after
  the container exits makes the wait run to its 60 s cap. That is fragile whatever the
  benchmark shows.
- The gateway retries admission every 100 ms, so the gateway is not where the time goes.
- The recycle phases (stop / baseline / replace / application) **are already recorded** in the
  directory via `RecordRecyclePhase`. The collector did not export them before teardown.

Hypotheses, in order: (a) the baseline wait running near its 60 s cap; (b) vLLM's own boot
(imports, engine-core process start, weight load, KV profiling) taking ~40–55 s; (c) a mix of
both. One exported phase timeline settles which.

## 4. Workstreams

### A. Session setup path (target: TTFT overhead < 10 ms p50, < 20 ms p99; no first-message step)

- **A1. Measure each stage, per session (offline, $0).** Add `httptrace` connect / TLS /
  first-byte to the gateway's upstream dial. Time each admission sub-step. Have the worker
  ingress return its own check time in a response header that the gateway strips. Record it
  all in the existing session timing (`RecordTiming`) and Prometheus. Make the bench collector
  export per-session timelines and recycle phases **before** teardown.
- **A2. Remove the worker's per-request control-plane call (biggest single win, ADR needed).**
  The agent already runs its replicas and renews its membership, so it knows locally which
  replica generation it is serving. Keep a local serving set, updated by the agent's own
  state transitions and its renewal loop. Fence with the epoch the agent already holds.
  Trade-off to write down in the ADR: staleness is bounded by the renewal interval. The
  gateway's own `BeginUpstream` fence and the epoch-bound mTLS identity still stop a stale
  gateway from reaching a replaced replica.
- **A3. Reuse gateway → worker mTLS connections.** One `http.Transport` per worker identity
  (the identity is epoch-specific, so a rotated worker never reuses an old connection),
  shared across sessions, with a small pre-warmed idle pool per active worker. A WebSocket
  upgrade can take a pooled connection. Saves 2 Stockholm↔Finland RTT plus signing on every
  session. Add a TLS session cache as the fallback.
- **A4. Shrink admission from ~25 ms to under 5 ms.** Cache the serving app spec per revision
  in memory (the code already detects `errRevisionChanged`). Collapse the grant lookup and the
  admit transaction into one round trip (a CTE or a SQL function). Take `RemoveWaiter` off the
  success path (do it asynchronously). Also: RDS `db.t4g.medium` is burstable, which breaks
  fairness rule 4, so move the bench to a non-burstable class.
- **A5 (later, an idea to evaluate).** Admit when the grant is minted, so connecting is only
  a redemption. This moves admission entirely off the TTFT path, but it holds capacity before
  the client connects. Decide after A1–A4 numbers are in.

### B. Recycle (target: echo < 2 s; vLLM: whatever is left once the platform waits are near zero)

- **B1. Diagnose locally for free.** Echo recycle runs on the Mac's Docker (CPU-only, no
  baseline wait). Break down the 8 s there with the A1 timeline. Unit-test `awaitBaseline` with
  a sampler that leaves a few MiB of residue: today it waits the full 60 s and then fails.
- **B2. Make the baseline check robust.** Give `BaselineToleranceMiB` a small non-zero
  default, sized from a real L40S sample. Check the GPU's process list (no compute processes
  left from this replica) together with the memory figure, and record the residue observed.
  This keeps the isolation guarantee (no process of ours left on the device) without stalling
  on driver noise.
- **B3. Check the weights once.** Today the whole bundle is re-hashed on every recycle.
  Verify once at prepare time, then mount it read-only (it already is) and re-check only
  file identity (inode, size, mtime) on recycle.
- **B4. Overlap recycle with the next session (capacity, not latency).** With one warm spare
  replica per app, hang-up → next admitted becomes admission time. The recycle then costs only
  GPU-seconds. Plan 23's economics lane should report **recycle GPU-seconds per session**,
  because that is where a 61 s recycle shows up on the bill.
- **B5. R&D spike: GPU checkpoint/restore of the app container (new idea, needs a go/no-go).**
  Snapshot the container once it first becomes healthy (CRIU + NVIDIA `cuda-checkpoint`), and
  restore that clean post-boot snapshot on every recycle and on new workers. Why it fits:
  - It is black-box: no model code.
  - It keeps the isolation property: every session starts from the same known-clean state.
  - It attacks recycle and cold start at once, the way Modal and Beam do.

  Risks:
  - Driver and runtime support for multi-process apps (vLLM's engine-core process).
  - Snapshot size: `--gpu-memory-utilization` reserves most of an L40S, so restore time is
    bounded by local NVMe speed. Estimate ~10–15 s, unmeasured.
  - Docker checkpoint support is experimental.

  Do a desk study first ($0), then one time-boxed GPU spike, which needs paid approval.

### C. Artifact delivery off the operator Mac (removes a 22-minute step and a failure mode)

The 1 GB weights upload from the Mac takes ~22 minutes, and the Mac sleeping already killed
one run. `raw_vllm.py` already fetches pinned Hugging Face weights and checks their hashes.
Use the same pattern on the platform side: upload a manifest of hashes, not the bytes, and let
an in-region builder (or the worker) fetch the pinned revision and verify each file against
the manifest. The provenance guarantee (pinned revision, exact hashes) stays as strong as
today.

### D. Then Phase 3

Once A–C land: right-size the bench topology (no t3 or t4g in the load path), then build the
saturation, fault and economics lanes. One more input from this review: waiting admissions
re-run the full admit transaction every 100 ms. Under saturation that becomes database load,
so plan for a notification (LISTEN/NOTIFY) instead of polling.

## 5. Order and cost

1. **A1 + B1** (instrument, local echo breakdown): offline, $0. Also gives a WAN-emulated
   local bench: gateway and worker containers with `tc netem` adding 10 ms, so later changes
   can be compared before any paid run.
2. **A3, A4, B2, B3**: offline, $0, covered by tests. Each is small and reversible.
3. **A2**: ADR first (it changes a trust check), then code.
4. **C**: offline build, verified on the next paid run.
5. **One paid confirmation run** (a Phase 2b re-run of bench-llm + both recycle lanes on the
   retained bake image): fresh user approval, reviewer pass and an explicit delta list first.
6. **B5 spike**: separate approval, after step 5's numbers.
7. **Phase 3** (D).

Success means: TTFT overhead under 10 ms p50, the 30 ms first-message step gone, echo recycle
under 2 s, the vLLM recycle cause named with exported phase timings, and no deploy that
depends on the Mac staying awake.

## 6. Risks

- The cost table in §2 is an estimate. If A1 shows a different split, re-order A2–A4 before
  writing code.
- A2 weakens a defense-in-depth check unless the ADR is right. The gateway fence and the
  epoch-bound identity must still hold on their own.
- Connection pooling (A3) must never carry a connection across a worker epoch or an identity
  change. Test it explicitly.
- B5 might not be feasible for multi-process GPU apps. It is a spike with a stop condition, not
  a commitment.

## 7. Modality guardrails (user direction, 2026-11-27)

The platform is for **realtime AI of any modality**: voice today, interactive world models,
and later robotics control models. Nothing in plan 24 may make it a voice platform.

**Audit (2026-11-27).**
- The core path is modality-neutral. The gateway relays opaque bytes over WebSocket, HTTP
  stream and WebRTC (through the TURN relay). The A1 setup stages are transport-level, and
  admission, recycle and metering are per session.
- Audio-named code exists only in the opt-in deeper-integration tier: `audio.playback_ack`
  in `pkg/gateway/jsonmap.go` and the ADR-011 playback ledger. Rename it to generic "output
  playback" the next time that tier is touched. It is not on the core path.
- `apps/fixtures/webrtc-media` already streams video (IVF) and uses data channels, so
  non-audio media is exercised in qualification. It is not benchmarked.
- **The bias is in the benchmarks:**
  - the plan-23 anchor is a voice assistant ("Alice");
  - the fixtures are echo, an LLM and speech-to-text;
  - the headline model metrics are TTFT and tokens/s;
  - plan 24a proposes a Pipecat voice app as the realistic Phase 3 workload.

**Rules.**
1. No platform code reads payloads or branches on modality. Anything a modality needs is a
   generic app-spec parameter (message size, rate, transport, reliability), never a
   `type: voice` switch.
2. Platform metrics are defined per message and per session:
   - setup stages and first output;
   - inter-output gap and jitter;
   - deadline misses;
   - bytes/s in each direction.

   Model metrics (TTFT, tokens/s, time to first audio) belong only to the benchmark lane of
   the model that has them.
3. Benchmarks cover **traffic shapes**, not one modality:

   | Shape | Example | Traffic | Metrics that matter |
   | --- | --- | --- | --- |
   | Conversational | voice agent (Pipecat: Whisper → vLLM → Kokoro, plan 24a) | small bursts both ways, turn-taking | setup, first response, reply latency |
   | Generative stream | interactive world model | small action stream in; large frames out continuously (e.g. 20–30 fps, 50 KB–1 MB each) | frame-interval jitter, sustained throughput, backpressure, stalls |
   | Control loop (later) | robotics policy | small messages at 50–1000 Hz each way, with deadlines | round-trip p99/p999, deadline-miss rate, head-of-line blocking |

   Start the generative-stream shape with a synthetic GPU frame-generator fixture, then use an
   open interactive world model. The control-loop shape needs an unreliable, unordered option
   (WebRTC data channel, or QUIC datagrams later): WebSocket over TCP alone adds
   head-of-line blocking.
4. Judge every plan-24 change against all three shapes:
   - A3 (pooled connections) helps all three.
   - B5 (checkpoint/restore) must cope with world models' large GPU memory footprint, where
     the snapshot size drives restore time.
   - The gateway's message limit (16 MiB default, gateway-wide) must not cap a large frame;
     make it app-declared if a world model needs more.
5. Phase 3 saturation runs at least the conversational and generative-stream shapes. Plan 24a's
   Pipecat app is one of them, not the only one.

**Open checks (no code yet).**
- Data channels end to end through the TURN relay under load.
- Idle-timeout semantics for streams that send continuously in one direction only.
- A per-app message-size limit.
