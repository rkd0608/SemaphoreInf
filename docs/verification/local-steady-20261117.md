# First full local run: steady WebSocket workload (Plan 20)

Run `20261117-2249-b4f1`, 22:49–22:54 UTC on 2026-11-17, commit `f60dfd1`, on the user's Mac
(darwin/arm64, Docker Desktop). The [local stack](../../infra/localstack/stack.py) ran the
whole platform as staging wires it: the API, two gateways and the controller with
`--provider local`, PostgreSQL 17.6, MinIO, a registry, a TLS edge, Prometheus, Grafana and
cAdvisor. The tester signed in through the real Auth0 tenant. No cloud resource was used.

Workload: the echo app with one warm worker and up to two, recycled after every session;
30 sessions of 8 s, two at a time, through `wss://api.sema.localhost:8443`. Teardown
verified no process, container, volume or network left.

These are local numbers. They describe the platform's own overhead and behavior, not VM
boot, network distance or GPU work (Plan 20, "What local numbers mean").

## Results

| Measure | Result |
| --- | --- |
| Deploy to first serving worker | 4.3 s |
| Worker launch (`controller_launch_seconds`) | p50 1.5 s |
| Replica start or recycle (`controller_start_seconds`) | p50 2.0 s, p95 4.7 s, 12 starts |
| Sessions | **14 served, 16 refused** with HTTP 503 |
| Queue wait, served sessions | p50 0.39 s, p95 2.05 s |
| Gateway admission (`gateway_admission_seconds`) | p50 1.42 s, p95 2.39 s |
| Gateway upstream upgrade | p50 14 ms, p95 24 ms |
| First useful echo, served sessions | p50 7.4 ms, p95 11.4 ms |
| Controller pass | p50 6 ms, p95 22 ms |
| Platform processes | each under 5% CPU peak and 33 MiB RSS; MinIO 232 MiB |
| PostgreSQL | top statement by total time: member lease renewal, 417 calls, 0.37 ms mean |

## Finding: the admission wait is shorter than a recycle

More than half the sessions were refused. Each refusal came about 2 s after the request:
the gateway's admission wait (`durable-gateway --queue-timeout`, default 2 s). A worker
recycles after every session, and a recycle took 2.0 s at p50 and 4.7 s at p95. A session
that arrived while both workers were recycling waited the full 2 s and was refused, though a
slot freed moments later. Served sessions show the same pressure: queue wait p95 2.05 s.

A GPU model's recycle will be far longer than this CPU echo app's. With the current default,
any app that recycles per session refuses most back-to-back sessions. The refusal carries
`Retry-After: 1`; the load generator does not retry. Options for the user to decide:
derive the wait from the app's startup timeout, make it an app setting, have clients
retry, or keep a warm spare during recycles.

## Harness corrections after this run

- Client latencies now cover served sessions only; refusals are counted with their reasons.
  The first report mixed refused sessions in as zeros.
- Container CPU and memory come from `docker stats` sampling. cAdvisor under Docker Desktop
  reported no container names, so the first report's container table was empty.

## Rerun after ADR-090, 2026-11-18

Run `20261118-0023-fee6`, 00:23–00:28 UTC, commit `ebd85e0`, same workload and machine. The
fixture still sets `recycle: restart_after_session`, so this isolates the admission change.

| Measure | Before (2 s cutoff) | After (ADR-090) |
| --- | --- | --- |
| Sessions served | 14 of 30 | **30 of 30** |
| Refused | 16 | 0 |
| Client retries | none possible | 0 needed |
| Queue wait, served sessions | p50 0.39 s, p95 2.05 s | p50 4.39 s, p95 4.57 s |
| Gateway admission | p50 1.42 s | p50 2.95 s, p95 4.79 s |
| Replica start or recycle | p50 2.0 s, p95 4.7 s | p50 2.4 s, p95 4.7 s, 29 starts |
| First useful echo | p50 7.4 ms | p50 6.4 ms |
| Run length | 84 s | 175 s |

Every session now waits for the recycling worker instead of being turned away; no refusal
and no retry was needed. The wait is the recycle itself: with two workers each restarting
after every 8 s session, sessions queue about 4.4 s. That cost is what ADR-089's warm reuse
removes; the next run with `reuse` measures it. Teardown verified nothing left.

## Warm reuse, 2026-11-18

Run `20261118-0032-ac6f`, 00:32–00:36 UTC, workload `steady-reuse`: the same sessions and
workers with `recycle: reuse` (ADR-089). Teardown verified nothing left.

| Measure | 2 s cutoff, restart | ADR-090, restart | ADR-090, **reuse** |
| --- | --- | --- | --- |
| Served | 14 of 30 | 30 of 30 | **30 of 30** |
| Queue wait p50 / p95 / max | 0.39 / 2.05 s / — | 4.39 / 4.57 / 4.59 s | **0.07 / 0.12 / 3.39 s** |
| Gateway admission p50 | 1.42 s | 2.95 s | **17 ms** |
| Replica starts in the window | 12 | 29 | **1** |
| First useful echo p50 | 7.4 ms | 6.4 ms | 4.4 ms |
| Run length | 84 s | 175 s | 126 s |

With the process kept warm, the only start was the second worker scaling up (3.5 s); the
one session that waited for it is the 3.4 s maximum. Every other session was admitted in
about 70 ms. The restart policy, not the platform's own admission path, set the queue wait
in the earlier runs. Workers still restart after abnormal session ends; none occurred.
