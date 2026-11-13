# S5 pilot readiness

On 2026-11-11 the user asked to start S5 and continue in a fresh Codex chat. Local pilot
preparation is active. The user asked Codex to select a team, model and workload for preparation.
The selection below defines an internal rehearsal. External pilot acceptance requires a named
team and agreement on its own workload and acceptance criteria. S4.5 still awaits the user's
scope decision, and S3 independent onboarding remains incomplete.

## Selected rehearsal

Use the SemaphoreInf project team and [Kyutai Moshi](../../apps/examples/moshi.json) for duplex
voice over the model's native Opus WebSocket. The existing one-H100 spec allows one session per
replica. In the [S3 technical proof](../verification/s3-moshi-result-20261108b.md), two successive
sessions returned decoded, non-silent audio during input and were metered once each. The spec pins
the upstream build context. Dependencies and weights are resolved by the upstream startup flow.
The [S4.5 fleet attempts](../verification/s45-fleet-result-20261108b.md) leave GPU fleet readiness
open. Any hardware rehearsal needs a separately reviewed plan and explicit run approval.

| Item | Internal rehearsal proposal |
| --- | --- |
| Workload | Use a fixed, non-customer speech recording. Stream 60 seconds of input per session and record whether decoded, non-silent output arrives while input is still flowing. Use the CPU echo fixture for the gateway, isolation, and usage checks. |
| Traffic | Run 20 sequential attempts against one warm replica, waiting for readiness after each recycle. Separately, submit a second connection while the first session is active. Require HTTP 503 within three seconds with no session ID, and verify that the admitted stream continues. The gateway admission timeout is two seconds. |
| Success and latency | Proposed warm-run screen: at least 19 of 20 attempts complete 60 seconds with duplex output and no unexpected disconnect. Record upgrade latency, time from upgrade to first decoded non-silent audio, and longest receive gap. Report p50 and p95 with the sample count. Set a latency SLO after measuring a baseline and confirming the team's needs. |
| Usage | Reconcile each connected session ID to one usage row, including sessions that end in a disconnect. Check that refused attempts have no session ID or usage row. Report session minutes and end reason over the run window. The rehearsal produces a usage statement for review. |
| Stop and cleanup | Stop on tenant isolation failure, usage mismatch, or a lost active stream during the saturation check. Before any authorized run, name the operator and set the time and cost limits. Stop new admissions, drain or end active sessions under the run plan, and confirm release in the allocation ledger and provider. |

The selected workload is a working baseline for local preparation and a future internal
rehearsal. The 60-second speech input and decoded-audio timing still need to be exercised with
the selected model. A one-week external pilot and its budget, data handling, billing terms,
SLOs and operator responsibilities remain open.

## Hardware rehearsal proposal, 2026-11-11

Use the single-sandbox topology from the successful S3 run: the pinned Moshi build context, one
H100, the unchanged app command, a contained agent, and a loopback gateway and PostgreSQL. The
launcher starts one sandbox, with a two-hour lifetime and one attempt. It checks the speech
fixture digest, waits up to 30 minutes for initial readiness and up to 150 seconds per recycle.
The S4.5 cold-start timeout remains a known failure mode. An overrun fails the attempt and
triggers cleanup.

The fixed input is [locally synthesized speech](../../infra/validation/fixtures/s5_moshi_speech.txt)
followed by a silent tail. The pinned recording contains 60 seconds of mono PCM16 at 24 kHz.
The probe records first decoded non-silent output and requires a subsequent input frame to
establish duplex overlap. It reports the number of latency samples, verifies session IDs against
the tenant usage endpoint, confirms the final fresh generation, and retires the app. The launcher
settles the compute reservation and verifies terminal sandbox status.

The [frozen proposal](../verification/s5-moshi-plan-20261111.json) reserves **$20** for sandbox
compute at the project's conservative combined rate of $10/hour. An approved run would raise
cumulative reservations from **$254.309999** to **$274.309999**. Image-build charges and actual
provider billing are unverified. Launch requires a matching single-use approval, the resulting
allowance increase, and fresh Modal test credentials supplied in the launcher's process environment.

[Local preflight](../verification/s5-moshi-cpu-20261111.json) round-tripped the entire 60-second
fixture through the actual Opus codec. A shortened run against an Opus echo server exercised the
gateway, PostgreSQL, saturation, usage and app retirement. The full 20-attempt schedule was
checked with simulated session results. The proposal validated offline before and after a
simulated matching reservation.

Recreate the proposal offline with the same Go 1.25 toolchain, pinned Moshi checkout, and a new
output filename:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /tmp/sema-s5-amd64 ./cmd/sema-app
python -m infra.validation.s3_run --pilot --binary /tmp/sema-s5-amd64 \
  --source-repo /tmp/sema-s3-moshi-source --output /tmp/sema-s5-proposal.json
```

## Starting point

| Pilot need | Existing implementation | First decision or check |
| --- | --- | --- |
| Tenant access | Tenant keys protect app deployment, status, logs and usage. The local gateway and reporting check below confirms the tenant boundary. | Confirm the external team's key issuance, rotation and access requirements. |
| Admission | The durable directory pins each session to a ready replica with free capacity. Replica admission increments capacity and creates the session in one transaction. | Agree on concurrent sessions and new session starts per tenant. Check whether the pilot needs a tenant cap beyond replica capacity. |
| Usage and invoicing | The API exposes tenant-scoped totals and session rows. The load harness reconciles session IDs with usage rows. | Agree on the invoice window, required fields and treatment of failed sessions before choosing an export format. |
| Success and latency | The load harness records session outcomes, media latency and cost per successful session-minute. | Set the pilot workload and thresholds for session success, queue wait, first audio or other first media, and steady delivery. |
| Operator response | The allocator has ownership and cleanup records. The fleet launcher now keeps step output and failure reports. | Agree on the pause, drain and cleanup procedure for the pilot's deployment. |

Implementation references are [the tenant API](../../pkg/appapi/server.go), [usage reports](../../pkg/appapi/reports.go),
[durable admission](../../pkg/directory/appdir/sessions.go), and [the load harness evidence](../verification/s4-4-load-harness.md).
[S4.5 evidence and its pending scope decision](../verification/s45-fleet-result-20261108b.md)
remain part of the pilot readiness review.

## Local verification, 2026-11-11

[The tenant session and reporting check](../../pkg/appapi/pilot_test.go) passed three runs with
Go's race detector and a private PostgreSQL 17 instance. It used the durable gateway and deploy
and reporting handlers with two tenants and an in-process WebSocket echo upstream.

- A second tenant's valid key received HTTP 404 when requesting the other tenant's session route.
- A second connection to an occupied one-slot app received HTTP 503 without a session ID. The
  admitted connection still exchanged its binary payload.
- Each tenant's completed session appeared once in its own usage details and totals. Filtering
  by the other tenant's app returned no rows. A tenant key could not read operator allocations.
- Focused regressions also passed for concurrent capacity enforcement, exactly-once release,
  usage reconciliation, and treatment of idle and failed capacity in the cost estimate.

To repeat against a local test database, set `SEMA_TEST_PG` and run
`go test -race -count=3 ./pkg/appapi -run '^TestPgTenantSessionAndReportingIsolation$'`.
The check creates and drops its own schema. The PostgreSQL instance used for this verification
was stopped. Model performance, external onboarding and fleet behavior remain open.

## Brief to complete with the external team

| Item | Pilot input |
| --- | --- |
| Team and technical contact | Pending |
| Image, transport, model readiness and typical session duration | Pending |
| Expected concurrent sessions, starts per minute and peak traffic | Pending |
| Success and latency targets, including the session failure behavior the team can accept | Pending |
| Usage statement fields, measurement window and billing treatment | Pending |
| Data handling, access and retention requirements | Pending |
| Cost limit, one-week observation window and conditions to pause traffic | Pending |
| Owner who can drain sessions and verify resource cleanup | Pending |

Turn the agreed external requirements into a short acceptance checklist. Reuse the current
endpoints and harness for local checks. Implement a production control once a pilot requirement
exposes a specific gap. Use [the S5 execution cards](13-execution-handover-20261108.md) for the
one-week acceptance and stop criteria.
