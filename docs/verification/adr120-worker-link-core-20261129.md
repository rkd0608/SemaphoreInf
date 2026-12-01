# ADR-120 worker link core, local (2026-11-29)

Scope: the library half of [ADR-120](../adr/0120-worker-dial-out-link.md), acceptance item 1.
Local only: no cloud, no paid run, no stack. Not yet wired into `sema-app prepared-worker` or
the durable gateway (no `--worker-path` flag yet), so no binary uses it.

## Built

- `pkg/workerlink` (new): gateway listener (TLS 1.3, worker client certificate, epoch live
  check, yamux client), stream `Dial` that plugs into the gateway transport, and the worker side
  (outbound links to every gateway, a `net.Listener` of gateway-opened streams, epoch rotation
  with GoAway and drain, jittered backoff).
- `pkg/ingress`: both certificate kinds carry server and client use (`linkUsages`); exact URI
  identity checks unchanged. `PeerIdentity`, `ParseWorkerIdentity`, `IsWorkerIdentity`,
  `VerifyPeer`. `GatewayClient.UseLinks` makes per-identity transports dial link streams
  (`DialTLSContext`) and refuse plain dials. `Worker.LinkCredential`, `WithLink`/`OnLink`: the
  ingress accepts a request only over TLS or a verified link.
- `appdir.Store.PreparedWorkerEpochLive`: the gateway's live check (same conditions as the
  epoch-token lookup, without the token).
- Dependency: `github.com/hashicorp/yamux v0.1.2` (MPL-2.0), accepted with ADR-120.

## Review

A Go review of the first draft found no critical issues. Fixed before this note: hot redial loop
after a post-handshake refusal (backoff resets only after 10 s of uptime), plain-HTTP bypass in
link-mode transports, links per epoch capped at 4 (oldest closed), link closed at worker
certificate expiry and on a failed 30 s live recheck, `Dial` tries free slots on every link
before a bounded wait, per-source handshake share (8 of 64) and live checks under their own
bound, worker accept pump and drain exit with the context. Left as known: yamux `Close` is a
half-close, so a stream slot is released before the stream fully ends (bounded by yamux's 5 min
close timeout); the worker trusts the gateway and keeps no stream cap of its own.

## Gates (exit 0 unless noted)

- `go test -race -count=3 ./pkg/workerlink`: 12 tests pass (end-to-end request through a link
  to the serving replica only, warm-up over the link, no-link dial, dead epoch refused, foreign
  CA and gateway-as-worker refused, worker refuses a non-gateway peer, worker-opened stream
  closes the link, epoch rotation, client-only gateway certificate refused, plain request
  refused by the ingress, refused worker backs off, links per epoch capped, link mode never
  dials plain HTTP).
- `go test ./pkg/ingress` (adds `TestParseWorkerIdentityRoundTripsAndRefusesLookalikes`), pass.
- `SEMA_TEST_PG=<local dev postgres> go test -run TestPgPreparedWorkerEpochLive ./pkg/directory/appdir`: pass.
- `go test ./pkg/... ./cmd/...`: exit 1 only from the known `pkg/agent` echo source/spec
  drift (8 tests) and one load-dependent flake, `TestAppProxyMetersAdmissionAndModelAgnosticTimings`
  (reads the live-session gauge right after the WebSocket dial; plain HTTP backend, no ingress;
  passed 5 of 5 reruns and 2 of 2 package reruns).
- `gofmt -l`, `go vet`: clean. `golangci-lint`: cannot typecheck (installed build predates the
  repo's Go version; known).

## Next (ADR-120 acceptance items 2-4, local)

Wire `--worker-path=dial|link` into `sema-app prepared-worker` (link mode: no ingress listener,
`workerlink.Worker` + `http.Server{ConnContext}`) and the durable gateway (`--worker-link-listen`,
`UseLinks(gateway.Dial)`, live check `PreparedWorkerEpochLive`); deliver the gateway link list
with the epoch credential; reissue gateway certificates with server use; then the local stack,
kill/restart/rotation suites and the dial-vs-link timing pass.

## Docker-backed WebSocket check, 2026-11-29 ET

`TestPgDockerPreparedFleetRealWorkers` passed in both dial and link modes with the same compiled
worker, pinned Python Echo image, local PostgreSQL, and local MinIO. The test exercised gateway
readiness and granted WebSocket sessions, kept a session pinned while its successor revision
warmed and was promoted, confirmed worker drain, and recycled a replica to a new container and
generation. Link mode kept the configured worker ingress port closed. The fixture verified
worker cleanup, and the wrapper confirmed an empty test Docker inventory and stopped both
temporary services.

The fixture runs the durable gateway and proxy in process. The authenticated `stack.py` flow,
SSE, worker-kill and gateway-restart acceptance, and the paired latency comparison remain open.

## Gateway discovery on epoch join, 2026-11-29 ET

The API validates its operator-configured `SEMA_WORKER_LINK_GATEWAYS` list at startup and includes
`link_gateways` in the authenticated join response alongside the epoch certificate. Link-mode
workers apply the list after installing that certificate. Each epoch dials only its own list.
A successor epoch opens links to its new list while the old links refuse new streams and drain
streams already open. An explicit worker override still supports a fixed list.

The Docker-backed WebSocket lifecycle passed in both modes again. The link-mode worker used
`--worker-path=link` and obtained its gateway address from the API. Its ingress port stayed
closed. Temporary PostgreSQL and MinIO stopped, and the test left no labeled Docker resources.
The earlier rerun encountered MinIO's free-space threshold. Removing disposable outputs from
completed local tests restored enough space for both modes.

The race tests cover switching gateway lists across epochs, keeping an open stream during the
drain, and refusing new streams on the retired link. The authenticated stack flow and hosted
private networking remain separate acceptance steps.

## Local Echo comparison, 2026-11-30 ET

The compiled CPU worker comparison collected 100 direct and 100 platform WebSocket
sessions in each mode after five warm-ups. Platform Echo p50 measured 5.140 ms
with dial and 2.739 ms with link. Both used the same workload/image/artifact pins
and retained one reuse generation. The wrapper confirmed cleanup. Direct traffic
used the app's plaintext loopback port. SSE/model TTFT, the authenticated stack,
gateway restart and worker-loss acceptance, and hosted private networking remain open.
[Comparison and raw evidence](plan28-session-comparison-20261130.md).

## Local SSE comparison, 2026-11-30 ET

Run `5YXwHP` extended the compiled Docker CPU worker comparison to streaming HTTP
in both modes. Each direct and platform arm collected 100 measured streams plus
five warm-ups. The client verified exact events and a visible streaming interval,
with 105 matching platform usage rows per mode. Local first-event p50 was
23.621 ms for dial and 24.498 ms for link. The fixture deliberately delays output.
All owned resources were verified clean. The authenticated stack, gateway restart,
worker loss, model TTFT and hosted network acceptance remain open.
[SSE measurements and scope](plan28-sse-comparison-20261130.md).

## Local orderly gateway restart and worker loss, 2026-11-30 ET

Run `0XB0Dx` passed the compiled CPU worker fault fixture in dial and link modes.
An orderly gateway restart advanced its epoch, and the link worker redialed the
recreated listener before a fresh session served on its existing replica generation.
A worker SIGKILL ended the live session explicitly. After fixture-owned outer
cleanup, reconciliation recorded `inner_cleanup=unobserved`; the scaler created a
distinct allocation that served a new granted session. Eight exact session/usage
receipts survived repeated settlement unchanged, and independent cleanup passed.
This is bounded local acceptance, with one sample per mode. Corrected RS-01 load,
abrupt gateway process loss, the authenticated stack and hosted proof remain open.
[Fault fixture, measurements and scope](plan28-worker-path-faults-20261130.md).
