# Plan-23 Phase 2: LLM TTFT/tokens-s vs raw vLLM, and recycle (L40S, Stockholm) — 2026-11-27

Real cloud, operator-approved, kept live (teardown only on the operator's word:
`dist/bench-20261127-p2/teardown-all.sh`). Campaign `bench-20261127-p2`, plan `5a08a441…`,
run `s5-20261127-2004-39c4`; AWS eu-north-1 control plane + in-region load client
`i-0ec693a882326dcf6`; Nebius eu-north1 L40S worker from the pre-pull bake
`computeimage-e00n1kr88svd73pb62`; raw vLLM `benchraw-20261127-195737`. Setup and code:
[bench-phase2-prep-20261127.md](bench-phase2-prep-20261127.md); deltas vs run-bench-7:
`dist/bench-20261127-p2/delta-vs-run-bench-7.md`.

## Results

**bench-llm.** Warm replica (`reuse`). 120 paired sessions; the first 10 are warm-up, so
110 are measured per arm. Every answer was exactly 128 streamed tokens (greedy, `ignore_eos`).
Both arms ran the same vLLM image, command, flags, container limits and weights.

| ms / tokens·s⁻¹ | p50 | p95 | p99 | max |
| --- | --- | --- | --- | --- |
| TTFT direct (raw vLLM, https) | 45.7 | 47.7 | 48.2 | 50.4 |
| TTFT through the platform | 107.9 | 132.5 | 152.8 | 158.9 |
| **TTFT overhead (per quantile)** | **62.1** | **84.9** | **104.7** | |
| TTFT platform − direct (paired by index) | 60.6 | 87.2 | 106.3 | 112.5 |
| tokens/s direct | 111.7 | 113.8 | 114.3 | 114.7 |
| tokens/s through the platform | 110.0 | 112.1 | 112.9 | 113.3 |

- Streaming throughput is essentially unchanged: tokens/s p50 is about 1.5% lower through the
  platform.
- TTFT carries about 60 ms of platform overhead, versus 2.6 ms for the echo in Phase 1.
- The HTTP-stream TTFT runs from the request send, so the platform arm includes gateway
  admission inside the request: each HTTP session is a new admission. The echo number measured
  only after the upgrade. **Where the ~60 ms goes is not yet diagnosed** (admission, upstream
  dial, TLS on the hops); do not quote it externally before a per-hop breakdown.
- Benchmark: `dist/bench-20261127-p2/run-bench-1/bench-llm/benchmark.json`.

**bench-recycle (echo).** `restart_after_session`, closed loop, n = 30. Hang-up → next session
admitted: p50 8.0 s, p95 9.3 s, max 10.4 s. Benchmark:
`run-bench-1/bench-recycle/benchmark.json`.

**bench-llm-recycle (vLLM restart with weights on disk, the weights-present cold start).**
n = 30, all 31 sessions OK, usage clean. Hang-up → next session admitted: p50 61.3 s, p95
61.5 s, max 62.8 s. Benchmark: `run-bench-1/bench-llm-recycle-resume-11ad0043/benchmark.json`.
- The spread is very narrow (61.2 to 62.8 s), which suggests a fixed delay rather than model
  load. The agent's 60 s GPU baseline wait (`cmd/sema-app/main.go:388`) is a candidate, but
  that path errors on timeout, and no session failed. **The cause is unverified.** The next
  check is the agent's recycle timeline on the worker (stop, baseline, start, healthy).

**Cold start (single samples per workload, not distributions).** Deploy to ready, from the
moment the deploy is accepted. This is after the weights upload and includes the worker VM's
boot and enrollment:

| Workload | Deploy to ready |
| --- | --- |
| vLLM (`bench-llm`) | 282 s |
| vLLM (`bench-llm-recycle`) | 268 s |
| echo (`bench-recycle`) | 164 s |

The pre-pull bake did its job: the 11.5 GB vLLM runtime no longer times out at the 600 s startup
limit, as it did in R8. Whether the worker's pull reused the baked layers is not separately
proven: the image_pull phase time was not extracted.

## Incidents (all recovered, none changed a measurement)

1. Bake attempt a was killed when the Claude session ended. Its leftovers were reconciled
   empty and it was retried detached (b passed).
2. The first stack run went offline because this Mac's network filtered TLS for
   `*.tryproxima.xyz` by SNI. The operator fixed the network.
3. `bench-llm-recycle` failed twice:
   - once because the laptop slept during the 1 GB weights upload from the Mac;
   - once because the HTTP-stream client capped its wait for response headers at 10 s. Fixed
     (`pkg/loadtest/run.go`: the wait is bounded by the dial deadline), the client rebuilt as
     `3c1d2d8a…` and the workload rerun alone.
4. Built-source provenance: the pack's versions of six load-tool and fixture sources were held
   in the tree during freeze and runs (`dist/bench-phase2-20261127/hold-sources.sh`); the
   Phase 2 versions were restored and their hashes verified afterwards.

## Open

- A per-hop breakdown of the ~60 ms TTFT overhead, and of the Phase 1 bimodal 30 ms step.
- The cause of the constant ~61 s vLLM recycle.
- The weights upload runs from the operator Mac (about 22 minutes per deploy). Move it in-region
  or cache it across orgs.
