# Plan-23 Phase 1: direct-vs-proxied echo overhead (L40S, Stockholm) — 2026-11-27

Real cloud: AWS eu-north-1 (Stockholm) control plane and in-region load client; Nebius
eu-north1 L40S worker and raw same-GPU container. Operator-approved, kept-alive run.

## Result

Run `s5-20261127-0211-14e8`, plan `b862b451…`, rerun at 02:39Z on the kept stack
(`dist/bench-20261126/run-bench-7/result-resumed-023903.json`, status complete).
Benchmark: `dist/bench-20261126/run-bench-7/bench-echo-resume-80203b80/benchmark.json`.

| matched echo (ms), n=100 each | p50 | p95 | p99 | max |
| --- | --- | --- | --- | --- |
| direct (raw L40S container, wss) | 10.93 | 11.61 | 11.79 | 11.79 |
| proxied (ALB → gateway → L40S worker) | 13.54 | 40.83 | 40.92 | 40.92 |
| **overhead (per quantile)** | **2.61** | **29.22** | **29.13** | |
| paired platform − direct (per index) | 2.53 | 29.43 | 30.11 | 30.32 |

- 100/100 sessions ok on both arms; 100/100 pairs; generator not bound (0 skipped arrivals,
  CPU 0.04%, send lateness p99 2 ms); usage reconciliation clean.
- **Bimodal:** 92/100 pairs ≈ 2.5 ms overhead; 7/100 pairs have a constant ≈ 40.9 ms platform
  echo against an unchanged ≈ 11 ms direct echo (indices 6, 17, 42, 50, 63, 74, 75); 1 between.
  The p95/p99 overhead is that mode, not noise. A fixed ~30 ms step suggests a TCP
  delayed-ACK/Nagle interaction on one platform hop — **unverified hypothesis**; next check is
  per-hop timing (gateway `first_response`/upstream metrics vs client) for those indices.
- Context: gateway admission p50 25.5 ms; deploy-to-ready 110.6 s (one cold-start sample);
  worker VM create → enrolled ≈ 100 s (02:39:54 → 02:41:34).

## Bimodal step: offline narrowing (2026-11-27, from retained `paired.json` + `report.md`)

- `matched_echo_ms` is the **first** echo of each session only (`pkg/loadtest/run.go` read loop);
  the WebSocket ping RTT is measured separately afterwards and is **not** elevated for the slow
  sessions (median 8.5 ms vs 6.3 ms).
- The 7 slow sessions are slow at **session setup**: admission p50 194 ms vs 109 ms for the rest,
  and usage duration delta 48.7 ms vs 19.9 ms. Gateway `upstream_upgrade_seconds` p50 77 ms /
  p95 143 ms shows the same tail on the gateway's per-session upstream dial (fresh mTLS transport
  per session, `pkg/gateway/app_proxy.go` dialUpstream).
- So the step is a one-time ~30 ms cost on a session's first frame that comes with a slow
  upstream setup. Steady-state per-message latency is not affected. That rules out a per-packet
  Nagle/delayed-ACK effect on the client to ALB hop. The remaining suspects are the gateway to worker hop or the
  worker ingress to container hop at session start. **Cause still unverified**: the per-session
  gateway timeline was not retained, and the stack is torn down. Next run: log per-session gateway
  upstream-dial and first-response times keyed by session id.
- External quoting: p50 overhead (2.6 ms) is steady-state. Quote p95/p99 only as
  "first-message on a new session" until the cause is fixed.

## Method (fairness rules, plan 23 §6)

- In-region load client: `i-0db315995f81b4312` (m6i.large, staging services subnet, egress via
  the NAT `13.62.125.46/32`) — not the operator's Mac. API name pinned to the public edge
  (the VPC's private zone maps it to the internal balancer).
- One harness, one schedule: a single `sema-app load` with `direct_websocket_url`
  (`pkg/loadtest` CompareDirectWebSocket) — platform pass, then the same seeded fixed schedule
  (seed 23, 100 sessions, 2 s each, 4500 ms arrivals, concurrency 1) against the raw container
  with no credential, grant, session ID or usage reconciliation; pairs by index.
- Same GPU both arms: L40S `gpu-l40s-a / 1gpu-8vcpu-32gb`; worker image
  `computeimage-e00g8w87eh08hrkf55` (R8 bake, agent `0ee1415c…`).
- Both arms pay client TLS: the raw container serves `wss://89.169.102.248:8765/echo` with a
  certificate for its IP (trusted via `SEMA_CA_BUNDLE`).
- Load binary `8feec465…` built from current sources (provenance
  `dist/bench-load-client-20261127/load-client.json`); it carries the one Go change that lets
  the paired comparison dial a remote `wss://` endpoint. The platform binaries are the qualified
  pack's. During the run `pkg/loadtest/timing.go` was held at the pack's committed version
  (`9d58f58e…`) so the freeze's built-source check held; the new version is restored.

## Phase 1 scope status

| Plan-23 Phase 1 item | Status |
| --- | --- |
| Direct-vs-proxied overhead, n ≥ 100 | **Done** (above) |
| Cold start | One sample only (deploy-to-ready 110.6 s); not a distribution |
| Recycle | Not measured |

## Fixes this measurement depended on (all reviewed, tested)

Gateway → Nebius worker egress (Terraform); fail-fast + edge probe on a non-TLS API answer;
keep/rerun/teardown with no automatic teardown; in-region client (separate Terraform root,
SSM remote load, NAT hairpin + hosts pin); TLS raw container; paired remote-wss direct pass.
