# Local PostgreSQL session grant verification

On 2026-11-12, the transactional WebSocket grant path passed on macOS with PostgreSQL 17.11
and CPU echo fixtures. The checkout was based on `52f8f0b36189` with the working-tree grant and
test changes. The two named PostgreSQL tests passed five consecutive runs with the race detector
enabled. `go test -race ./... -count=1` with `SEMA_TEST_PG` set and `go vet ./...` also passed.
The temporary PostgreSQL server shut down after the run. Gateway subprocesses were killed and
reaped by the test fixture.

| Scenario | Observed result |
| --- | --- |
| One grant races across two real gateway processes | One WebSocket received a session ID and echoed bytes. The other received HTTP 401. PostgreSQL recorded one connected session and one held slot. The app subprotocol survived and credentials were stripped. |
| Scope, quota, and queue refusals | Foreign app and organization access, bad origin, mixed credentials, query credentials, malformed upgrade, and expired grants were refused. Organization and app quota refusals created no waiters. Capacity refusal left the grant usable. Revocation and pause stopped queued requests. |
| Queued grant during promotion | With the previous replica's slot held, the waiter appeared before promotion. The queued grant reached the candidate endpoint and its session row recorded the exact promoted revision. The existing socket continued to echo through the original endpoint. |
| PostgreSQL commits and its reply is lost | The test connection discarded the server reply and closed. The gateway recovered the stored claim, dialed the upstream once, and echoed bytes through the WebSocket. Reuse returned HTTP 401. The database recorded one claim, one session and one usage row, with zero holds and the restart-policy replica draining. |
| Abandonment and handshake failures | The expired pre-connection claim was swept twice, leaving zero holds and zero usage for that session. Both upstream rejection and client upgrade failure consumed their grants without usage. The two-process test finished with three usage rows for the three connected sessions, zero held slots and zero waiters. |

The grant fixtures exercise local directory and gateway authority. Managed-provider OIDC,
provider-backed allocation binding, and hosted worker qualification remain open.

Sources are [the two-gateway integration test](../../pkg/appapi/session_grants_test.go) and
[the PostgreSQL wire fault test](../../pkg/directory/appdir/session_grants_test.go).

## Operator session duration, 2026-11-12

The operator can set `max_duration_s` through `PUT /v1/operator/orgs/{org}/session-limits`.
Omit `app` for an organization-wide cap. Set `app` for one application's cap. Values from 1 to
86,400 seconds set a cap and zero clears it. Omitted fields keep their current values, including
`max_held`. At admission the gateway uses the shortest of the grant, active app, organization,
and operator app limits. The connected timer uses that admitted duration.

The two-gateway test verified a cap set while the grant was already queued. The admitted socket
echoed bytes, then closed under the one-second app cap. PostgreSQL recorded one `max_duration`
usage row and released the slot. The lost-commit fixture verified that the recovered lease kept
the organization cap. Both focused PostgreSQL tests passed five race-enabled runs on PostgreSQL
17.11 at base `52f8f0b36189` with working-tree changes. The full Go race suite and vet passed,
and PostgreSQL shutdown was confirmed.

## Cleanup after possible upstream contact, 2026-11-12

The durable gateway commits a record of possible upstream contact before dialing. A grant may
start a dial only if its full dial timeout fits before the abandonment deadline. New admissions
begin with contact unset. The replayable directory migration treats older rows as potentially
touched because those gateways could dial without recording it.

An untouched abandoned hold releases capacity without a restart. A failed handshake after
possible contact, an expired claim after dial intent, or a gateway epoch loss after dial intent
drains the replica. New admissions wait for the remaining holds to clear, process restart, and
readiness. The worker uses its existing restart path, including the GPU-baseline check for GPU
workers. A connected session that settles through the gateway still honors the declared `reuse`
policy. Usage starts only after both handshakes and the connected-state commit.

The PostgreSQL wire fault test exercised admission commit reply loss, late dial refusal, abandoned
holds with and without dial intent, and gateway epoch replacement. The two-gateway grant test
observed capacity refusal during drain after both upstream rejection and a failed client upgrade.
Both grants remained consumed, and neither failed handshake produced usage. A separate running
agent and CPU echo process test observed a new process identity and generation after a failed
client upgrade. A new WebSocket echoed through the replacement and produced one usage row.
Successful settlement kept that process available under `reuse`. Worker shutdown removed the
listener. The focused tests passed three race-enabled runs on macOS with PostgreSQL 17.11 at
base `52f8f0b36189` with working-tree changes. The full Go race suite and `go vet ./...` passed,
and temporary PostgreSQL shutdown was confirmed. This evidence covers the local PostgreSQL and
CPU process path.

## CORE-01d admission transaction, 2026-11-16

The directory takes the live gateway member lock, then the app registry lock.
It reads the active revision and traffic mode under the app lock. Grant-based
admission then locks the grant and issuer, serializes applicable quota checks,
and takes a ready replica slot and its live agent fence. The hold, session row,
and grant redemption commit together. Queuing and duration limits are reapplied
when an eligible claim is attempted. [Transaction](../../pkg/directory/appdir/sessions.go) ·
[Grant and issuer locks](../../pkg/directory/appdir/session_grants.go)

The compiled prepared fleet test now asserts the stored organization, app,
revision, allocation, replica, generation and gateway epoch after each granted
WebSocket echoes through mutual TLS. It checked the original revision, the
promoted revision and a fresh generation after recycle. The race-enabled
two-gateway grant and WebRTC tests also passed with queued admission revalidation
and parallel capacity checks. The run used PostgreSQL, MinIO and Docker at
base `e51e49759d58` with the test assertions in the working tree. The local
provider launched compiled workers. Worker retirement and test resource cleanup
were confirmed. This closes CORE-01d's admission transaction. Hosted authority
and AWS enrollment remain in CORE-01a and CORE-06b.
