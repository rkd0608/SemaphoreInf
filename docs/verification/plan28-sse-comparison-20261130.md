# Plan 28 local SSE session path

2026-11-30 ET. This is `P28-SESSION` in Plan 28 and local streaming acceptance
under ADR-120. The compiled CPU worker runs a weights-free HTTP server that emits
three exact SSE events after sending response headers. The first event is delayed
10 ms and each following event has another 10 ms delay. The client verifies the
event order, delimiters and complete response body.

The fixture sets `TCP_NODELAY` and the client requires at least 5 ms from observing
the first event to completing the response. This verifies an observable stream
through both paths. The application deliberately waits 20 ms between the first
and last writes. These delays describe the test workload.

The rehearsal compares direct and platform requests in both dial and link modes.
Each cohort uses five warm-ups and 100 measured sessions. The client records
headers, first event and response completion with its monotonic clock. Direct
traffic uses the app's plaintext loopback port. Platform traffic traverses the
durable gateway, session admission and authenticated worker ingress. Grant minting
precedes the measured request. The link worker must keep its ingress port closed.

Every platform response must carry a session ID and settle to exactly one matching
PostgreSQL usage row at the original replica generation. The reusable worker
generation must stay fixed throughout the cohort. Dial and link modes use matching
image, spec and artifact pins. The receipt requires 100 ordered observations,
three complete events per stream and the expected delayed output boundaries.

The same wrapper repeats the WebSocket and deployment cohort checks and retains
source/runtime pins and independent worker, registry and service cleanup receipts.
This workload measures transport to fixture output. Real-model TTFT, the
authenticated application stack, restart/loss faults and hosted networking remain
open in their respective campaign rows.

The initial run `N8LKiu` failed because the fixture expected a Content-Length body
while the gateway forwarded chunked framing. The corrected fixture reads either
framing with a 64-byte body bound. Run `NlNb0t` passed the event and usage checks
but its direct-arm timestamps showed events arriving together. It retained its
results and verified cleanup. The final fixture disables small-write buffering
and tests the visible streaming interval.

| Final local platform sample | Dial | Link |
| --- | ---: | ---: |
| First event p50 | 23.621 ms | 24.498 ms |
| First event p95 | 29.999 ms | 29.147 ms |
| Response completion p50 | 47.882 ms | 48.347 ms |
| Response completion p95 | 55.711 ms | 56.113 ms |

Each mode completed 100 measured direct and platform streams and matched 105
usage rows including warm-ups. Direct first-event p50 was 15.886 ms in the dial
cohort and 16.411 ms in the link cohort. Modes ran sequentially. These single
local cohorts include the fixture's explicit delays and Docker Desktop scheduling.
Their tail statistics retain the sample count.

Final run `5YXwHP` exited zero with all 818 source identities matched. The wrapper
verified cleanup of seven worker allocations and PIDs, registry and relay,
PostgreSQL and MinIO, then settled its local job. Deployment, WebSocket, SSE and
prepared lifecycle checks passed along with the selected Go/load suites and 118
Python checks. Five offline receipt checks refused incomplete events, collapsed
streaming, a wrong protocol, a short arm and a mismatched image.

The retained report `/private/tmp/p28-sse-comparison-final/campaign-report.json`
has SHA-256 `b165d450dae6b065f2940cf7fb9ef656c31cbaea0e533ee59cb5704b9ccda8e3`.
It hashes all raw samples, runtime/source pins and cleanup receipts. All hosted
verdicts remain blocked and `launch_ready` is false.

[Plan 28](../plan/28-deployment-recycle-economics.md), [ADR-120](../adr/0120-worker-dial-out-link.md) and [WebSocket baseline](plan28-session-comparison-20261130.md).
