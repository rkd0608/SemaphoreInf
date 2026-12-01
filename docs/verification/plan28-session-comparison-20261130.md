# Plan 28 local WebSocket session comparison

2026-11-30 ET. The comparison runs a compiled Docker CPU worker against local
PostgreSQL and MinIO in each of the `dial` and `link` modes. Both use the same
image, spec, artifacts and one-slot `reuse` policy. Five warm-up sessions precede
100 measured direct sessions and 100 measured platform sessions per mode.
Direct/platform order alternates by sample index. Dial and link modes run sequentially.

| Platform measurement | Dial p50 | Link p50 | Dial p95 | Link p95 |
| --- | ---: | ---: | ---: | ---: |
| WebSocket connection | 15.410 ms | 13.477 ms | 24.205 ms | 23.251 ms |
| One verified Echo exchange | 5.140 ms | 2.739 ms | 7.871 ms | 4.497 ms |

Direct Echo p50 was 1.298 ms for the dial cohort and 1.133 ms for the link cohort.
The direct arm connects to the app's plaintext loopback port. Platform traffic
includes session admission, gateway routing and authenticated worker ingress.
Grant creation is outside the measured connection interval. These observations
describe the local transports and workload. Model TTFT and hosted latency need
their own measurements.

Each platform arm settled all 105 sessions, including warm-ups, to matching
PostgreSQL usage rows with the same replica and generation. Every response matched
the sent Echo bytes. The link worker kept its ingress port closed and obtained
its gateway address through the control-plane join. Both workers were released
through the existing operator path and their processes and containers were checked.

The receipt retains individual samples, release identities, the source inventory,
compiled CLI and image pins, and the independent cleanup checks. It refuses
missing or duplicate Go passes, short sample sets, invalid durations, repeated
session IDs, mismatched usage counts and different workload inputs between modes.

Run `6ELhTp` exited zero with all 818 source identities matched. Independent
cleanup checked five worker allocations and five PIDs across the combined
prepared rehearsal, along with the disposable registry and relay. PostgreSQL
and MinIO stopped and the local job settled. The repeated delivery, prepared
lifecycle, selected Go and load suites and 118 Python checks passed. The optional
external Echo test was skipped. Five additional offline checks rejected short
samples, duplicate session IDs, incomplete usage, different images and NaN timings.

The report `/private/tmp/p28-session-comparison-a/campaign-report.json` has SHA-256
`7f401291797fd000980a9bae5f44875ab50cc7f9af5d161e0b15f0887b514c70`.
It retains raw comparison files, their hashes and distribution summaries.

SSE/model TTFT, gateway restart, worker kill, continuous model soak, capacity
economics and the reviewed paid campaign freeze remain open. The campaign remains
a draft and the default transport still requires its remaining acceptance gates.

[ADR-120](../adr/0120-worker-dial-out-link.md) and [Plan 28](../plan/28-deployment-recycle-economics.md).
