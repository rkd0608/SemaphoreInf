# Semafore pilot-shaped run, 2026-12-02 (s5-20261202-1923-165c)

Real AWS stack in us-east-1 behind api.semafore.app and console.semafore.app: 2 gateways, controller,
API, relay, analytics, Multi-AZ RDS PostgreSQL 17 (db.t4g.medium), 2 CPU workers (t3.small).
CLI signed in through console.semafore.app (device code). Plan 84cf3b15f76c, status **partial**:
16 of 18 workloads passed. The stack was kept up after the run.

Times are milliseconds, p50 / p95. "Wait" is admission queue time; "first" is the first useful reply
after admission. Deploy is seconds from `sema-app deploy` to ready.

| Workload | Result | Sessions | Wait p50 / p95 | First reply p50 / p95 | Deploy s |
| --- | --- | --- | --- | --- | --- |
| steady-reuse | complete | 30, outcomes {'ok': 30} | 175 / 8,311 | 24 / 34 | 55.07 |
| cold-start | complete | 1, outcomes {'ok': 1} | 68,111 / 68,111 | 51 / 51 | 2.71 |
| ramp | complete | 24, outcomes {'ok': 22, 'generator_limited': 2} | 41,870 / 65,772 | 32 / 62 | 33.52 |
| burst | complete | 12, outcomes {'ok': 12} | 40,950 / 66,552 | 26 / 35 | 31.02 |
| churn | complete | 200, outcomes {'ok': 200} | 185 / 309 | 30 / 63 | 25.3 |
| long-sessions | complete | 8, outcomes {'ok': 8} | 538 / 546 | 36 / 38 | 24.55 |
| http-stream | failed | - | - | - | - |
| rollout | complete | 40, outcomes {'ok': 40} | 173 / 6,294 | 27 / 85 | 24.49 |
| tenants | complete | 16, outcomes {'ok': 16}; 15, outcomes {'ok': 15}; 15, outcomes {'ok': 15} | 65,181 / 121,899 | 25 / 39 | 20.14 |
| webrtc-steady | complete | 12, outcomes {'ok': 12} | 76 / 11,157 | 281 / 338 | 22.24 |
| webrtc-burst | complete | 6, outcomes {'ok': 6} | 22,242 / 35,154 | 257 / 406 | 24.34 |
| console | complete | 10, outcomes {'ok': 10} | 181 / 229 | 29 / 36 | 24.36 |
| team | failed | 4, outcomes {'refused': 4} | - | - | 24.63 |
| worker-kill | complete | 40, outcomes {'ok': 38, 'disconnected': 2} | 6,188 / 6,249 | 26 / 37 | 28.61 |
| gateway-restart | complete | 40, outcomes {'ok': 38, 'disconnected': 2} | 172 / 7,898 | 24 / 36 | 26.32 |
| controller-restart | complete | 40, outcomes {'ok': 40} | 30,720 / 39,838 | 43 / 117 | 22.79 |
| postgres-restart | complete | 40, outcomes {'ok': 36, 'connect_error': 4} | 220 / 2,996 | 27 / 54 | 24.35 |
| turn-outage | complete | 2, outcomes {'refused': 2}; 3, outcomes {'ok': 3} | 126 / 336 | 236 / 522 | 23.4 |

## Failures

- **http-stream**: `KeyError: 'http_stream'`. The release pack has no HTTP-streaming fixture
  (`staging_target.py` reads `plan["fixtures"]["http_stream"]`; the pack holds websocket and webrtc only).
  A harness packing gap; the product path was not exercised.
- **team**: the "second person" acted like the owner's own account: they could read the organization
  before joining, and redeeming the invitation sent to the second email returned 404, so every role
  check after it failed. Most likely the second browser profile reused the owner's sign-in (not yet
  confirmed by comparing subjects). The quota step was refused with HTTP 503
  for all 4 sessions; its cause is not yet checked.

## Reading the numbers

- Once a worker is warm, first reply is about 25-35 ms p50 for WebSocket and 260-280 ms for WebRTC.
- Admission waits of 40-68 s (cold-start, ramp, burst, tenants, controller-restart) are new CPU workers
  launching (controller launch p50 45 s). Warm capacity, not the gateway, sets the wait under bursts.
- Faults: a worker kill and a gateway restart each dropped 2 of 40 live sessions; a PostgreSQL failover
  gave 4 of 40 connect errors; a controller restart and a TURN outage lost none that were admitted.

Raw reports: `dist/semafore-pilot-20261202/work-2/<workload>/report.md` (not in git).
