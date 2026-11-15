# Local WebRTC admission and attachment verification (CORE-03c)

On 2026-11-14 WebRTC admission and attachment passed locally on macOS (PostgreSQL 17.11) on top
of `3a11b3d`. No cloud resource was used. This adds the admission layer on top of the CORE-03b
signaling contract ([local-webrtc-signaling.md](local-webrtc-signaling.md)). Scoped TURN
(CORE-03d) and real-browser media (CORE-03e) remain open, so no relay is configured yet and
sessions receive an empty ICE server list.

## Contract

- **Create.** `POST /v1/apps/{app}/webrtc-sessions` on the durable gateway
  ([handler](../../pkg/gateway/app_webrtc.go)) takes the existing session grant as an
  `Authorization: Bearer sg_…` header only. Origin, query (none accepted), credential and body
  (empty or `{}`, at most 1 KiB, unknown fields refused) are checked before the grant is
  redeemed. A CORS preflight passes only for the gateway's own origin and configured
  `--allowed-origins`; credentialed requests are never allowed.
- **One transaction.** Admission ([`acquireMember`](../../pkg/directory/appdir/gateway.go),
  [`admit`](../../pkg/directory/appdir/sessions.go)) reserves the slot, consumes the grant and
  stores the SHA-256 of a new one-use attach ticket in
  [migration 0037](../../infra/migrations/0037_webrtc_attachments.sql)
  (`app_webrtc_attachments`) with a 30 s attach deadline and the lease bounds fixed at
  admission.
- **Response, after relay setup.** `201` with `session_id`, `signaling_url`
  (`/v1/apps/{app}/webrtc-sessions/{session}/signaling`, relative to the gateway),
  `attach_ticket` (`wa_` + 64 hex), `attach_expires_at`, `ice_configuration` (browser
  `RTCConfiguration` member names, passed to `RTCPeerConnection` unchanged) and
  `max_duration_s`, with `Cache-Control: no-store`. The ticket is returned only after the
  gateway's `WebRTCRelays.SetUp` succeeds ([store and gateway](../../pkg/directory/appdir/webrtc_sessions.go)).
  A failed setup releases the hold as `relay_setup_failed` and answers `503`.
- **Attach.** The client opens the signaling WebSocket at `signaling_url` on any gateway with the
  ticket as a bearer header or the reserved subprotocol element `sema-attach.<ticket>`
  (browsers). One live gateway claims the unconnected session with `SELECT … FOR UPDATE` on the
  attachment and session rows; the claim moves the session to that gateway and epoch. The rest
  is the CORE-03a relay: the platform element is stripped, the app's subprotocols, frames and
  close codes pass through.
- **Clocks.** The attach window runs from admission. Once claimed, the 30 s handshake bound runs
  from the claim, so a late attach still has its full dial and connect time. Usage starts at the
  connected-state commit, as for every session.
- **Abandonment.** A grant-enabled gateway's sweep ends any unclaimed session past its deadline
  as `attach_timeout`, whichever gateway admitted it. Nothing reached the replica, so it is not
  recycled and nothing is metered. An unclaimed session inside its window survives the loss or
  restart of the gateway that admitted it; once claimed it ends with the claiming gateway.
- **Transport rule.** A WebRTC app is admitted only through this flow, and the create route
  only admits WebRTC apps: either mismatch answers `409` and leaves the grant unredeemed.
  Grant-based WebRTC signaling on `/v1/apps/{app}/sessions` (possible after CORE-03b) is now
  refused for that reason. Legacy tenant API keys on `/sessions` are unchanged.
- **Wiring.** `sema-app durable-gateway --session-grants` serves both routes with no relay
  configured.

## Evidence

| Test | Result |
| --- | --- |
| `TestPgWebRTCSessionAttachesOnceThroughAnyGateway`: grant redeemed once, ticket shape, 30 s window, default empty ICE list, seven wrong-ticket/session/app refusals, two gateways racing for one ticket (exactly one wins), replay refused, no metering before connect, one usage row | pass |
| `TestPgWebRTCHandshakeIsTimedFromTheClaim`: an attach 29 s after admission still dials; the claimed handshake expires 30 s after the claim and the replica drains | pass |
| `TestPgWebRTCAbandonedAttachReleasesTheHold`: expired ticket refused; the other gateway's sweep settles `attach_timeout`, hold released, replica stays ready, no usage | pass |
| `TestPgWebRTCRelaySetupFailureReleasesTheHold`, `TestPgWebRTCReturnsTheRelayConfiguration` | pass |
| `TestPgWebRTCUnclaimedSessionOutlivesTheAdmittingGateway`: admitting gateway leaves and rejoins, the session survives and attaches through the other gateway, then ends with it | pass |
| `TestPgWebRTCTransportMismatchKeepsTheGrant` (both directions) | pass |
| `TestPgWebRTCAdmissionThroughTwoGatewayProxies`: HTTP create on one durable gateway proxy, browser-carrier attach and signaling echo through another, ticket replay refused on the first, settlement with one usage row | pass |
| Gateway HTTP tests ([app_webrtc_test.go](../../pkg/gateway/app_webrtc_test.go)): response contract, eleven create refusals before admission, outcome-to-status mapping, CORS, eleven signaling refusals, browser and header carriers, routes absent without an authority | pass |
| Existing grant, signaling and reuse tests on PostgreSQL | pass (jobs `core03c-pg-1` to `-3`) |

Six mutations were each caught (jobs `core03c-mut-1`, `-2b`, `-3`, `-4`, `-5`, `-6b`): claiming
an already claimed ticket; settling unclaimed sessions with a lost gateway in the sweep; the same
at gateway rejoin; timing the attached handshake from admission; dropping the transport rule;
dropping the abandoned-attachment sweep.

The full `go test -race ./...` with PostgreSQL 17.11, MinIO, Docker and the compiled agent
(`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) passed (job `core03c-full-race-1`, cleanup
confirmed). `golangci-lint run` reports nothing new in the touched files; older findings and
formatter notes on untouched lines remain.

## Limits and next steps

- No relay exists yet: `ice_configuration.iceServers` is empty and only a client that can reach
  the worker's advertised host candidate connects. CORE-03d supplies a `WebRTCRelays`
  implementation (coturn outside the worker, relay-only policy) and must also revoke the relay
  when the hold is released; today nothing is revoked because nothing is set up.
- Relay setup failure consumes the grant: the client mints a new one. The hold is released.
- The signaling URL is relative; a client resolves it against the gateway it called. Behind a
  load balancer the attach may land on any gateway, which the claim supports.
- No real browser, no media and no hosted or EC2 run (CORE-03e). The CLI has no WebRTC command.
- Python suites were not run.
