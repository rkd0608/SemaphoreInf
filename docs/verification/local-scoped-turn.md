# Local scoped TURN verification (CORE-03d, part 1)

On 2026-11-14 the platform media relay and its session lifecycle passed locally on macOS
(PostgreSQL 17.11, loopback UDP and TLS) on top of `3a11b3d` with the uncommitted CORE-03c work.
No cloud resource was used. Real browser media is CORE-03e. The hosted relay host is not built
(see Limits).

## Decision

The blueprint named coturn. coturn filters peers by IP only and cannot revoke a credential before
it expires, so matching CORE-03d would have needed one coturn container per session plus a
security-group port rule. On 2026-11-14 the user chose a platform relay built on the pion/turn
Go library (`github.com/pion/turn/v4` v4.1.4) instead. It enforces the exact peer address and
port in code, revokes in-process and counts traffic. It still runs outside the worker VM.

## What it does

- **One relay per session** ([pkg/turnrelay](../../pkg/turnrelay/relay.go)). Each assignment
  starts its own TURN server on a free port from the operator's range. It listens on UDP, and
  for TURN over TLS on TCP with the same port number when a certificate is configured. It
  accepts exactly one credential: the session ID as the user name and a fresh 256-bit
  password. The response is relay-only ICE:
  `{"iceServers":[{"urls":["turn:H:P?transport=udp","turns:H:P?transport=tcp"],…}],"iceTransportPolicy":"relay"}`.
- **Exact peer** ([session.go](../../pkg/turnrelay/session.go)). TURN permissions are refused
  for any IP but the worker's. Each relay socket binds the private relay IP and exchanges
  datagrams only with the worker's exact `IP:port`. Anything else, in either direction, is
  dropped and counted. TCP allocations (RFC 6062) are not offered.
- **Activity.** Bytes to and from the worker and the time of the last datagram are counted per
  session. The gateway's idle bound consults them
  ([`AppActivitySource`](../../pkg/gateway/app_proxy.go)), so live media keeps quiet signaling
  open. One check extends the session by at most one idle period, and the maximum duration
  still applies.
- **Revocation.** Revoking stops the TURN server, closes every TLS client connection (pion
  closes only the listener) and every relay socket, and confirms none is left before it
  returns. It is idempotent. Each relay also closes itself when its grant expires: the attach
  deadline, plus the 30 s handshake, plus the session's maximum duration.
- **Control API** ([api.go](../../pkg/turnrelay/api.go), [client.go](../../pkg/turnrelay/client.go)).
  `POST /v1/relays`, `GET` and `DELETE /v1/relays/{session}`, behind a bearer token of at least
  32 bytes compared in constant time, with no-store responses. `sema-app turn-relay`
  ([command](../../cmd/sema-app/turn_relay.go)) refuses a control address that is not
  loopback or private.
- **Worker ICE address.** Migration 0037 adds `app_replicas.ice_address`. Agents report the
  published ICE UDP port in their slot claim (`ice_port`), for generic, local rollout and
  prepared-worker claims. The host is always the host of the replica endpoint the platform
  dials (the provider address for allocated workers), never one the worker reports
  separately. The address flows into the admission and the lease, and is the relay's only peer.
- **Session lifecycle** ([webrtc_relays.go](../../pkg/directory/appdir/webrtc_relays.go)).
  Before the relay is requested, `relay_assigned_at` records the intent, so any relay that might
  exist is revoked later. A failed request is revoked at once. Release by the attached gateway
  revokes immediately. A reconciler on every gateway's tick revokes the relays of all ended
  sessions, whatever ended them (abandonment, gateway or replica loss, fencing). It records
  `relay_revoked_at` only after the relay confirms, and retries otherwise.
- **Wiring.** `sema-app durable-gateway --session-grants --turn-control-url URL` with
  `SEMA_TURN_CONTROL_TOKEN`. The EC2 launcher's user data passes `--ice-udp-port` when
  `SEMA_EC2_ICE_UDP_PORT` is set ([launcher](../../pkg/provider/ec2prov/launcher.go)).

## Evidence

| Test | Result |
| --- | --- |
| `TestRelayForwardsOnlyToTheGrantedPeer`: relay-only ICE with UDP and TLS URLs on one port, duplicate session refused, wrong password and other session's name refused, UDP and TLS round trips to the worker, another port on the worker IP silently dropped, another IP's permission refused, injected datagrams from another source dropped, byte and activity counters | pass |
| `TestRevokeConfirmsClosure`: port exhaustion, revoke twice, no delivery after revocation, TLS client connection closed, port freed and reused, old credential refused | pass |
| `TestRelayExpiresOnItsOwn`, `TestGrantValidation`, control API tests (token, 400/409/503, revoke idempotent, stats after revoke) | pass |
| `TestPgWebRTCRelayIsScopedToTheWorkerAndRevokedAtRelease`: gateway admission through the real relay and control API; relay expiry equals the session's latest end; media from a pion TURN client reaches the worker's ICE echo; activity reported; release revokes; no delivery afterwards; revocation recorded | pass |
| `TestPgWebRTCRelayRevocationIsReconciledUntilConfirmed`: a live relay is never revoked; an abandoned session's relay is revoked by the reconciler; a failed revocation is not recorded and is retried | pass |
| `TestPgWebRTCRelaySetupFailureIsRevoked`, `TestPgWebRTCRelayNeedsTheWorkerICEAddress` | pass |
| `TestAppProxyIdleBoundCountsRelayedMedia` (failed first, then passed) | pass |
| `TestLauncherUserDataPublishesTheICEPortOnlyWhenConfigured` and profile refusals (failed to compile first) | pass |
| `TestParseTurnRelay` | pass |
| Mutations on the relay: same IP with any port; skipping TLS connection closure; no expiry; permission for any IP (survived first, caught after adding a permission assertion) | caught |
| Mutations on the lifecycle (jobs `core03d-mut-1` to `-5`): reconciler revoking live sessions; recording an unconfirmed revocation; no revocation at release; ICE host not taken from the platform endpoint; relay expiry without the handshake window | caught |

The full `go test -race ./...` with PostgreSQL 17.11, MinIO, Docker and the compiled agent
passed (job `core03d-full-race-1`, cleanup confirmed; PostgreSQL relay tests also in jobs
`core03d-pg-1` to `-3`). `golangci-lint` reports nothing in the new and touched files after
one De Morgan fix and a `gofmt` alignment.

Tests came first for the relay core, the gateway relay lifecycle, the proxy idle bound and the
launcher. The control API handler, its client and the `turn-relay` command were written before
their tests.

## Limits and next steps

- **Hosted relay host.** Not built. The hosted CPU run puts the control plane behind an ALB,
  which cannot carry UDP. The relay needs a public address (an Elastic IP or a UDP-capable
  NLB) for its listener range, a certificate for TURN over TLS, and a worker security-group
  rule admitting the ICE UDP port only from the relay's security group. This belongs to the
  hosted-run re-freeze, together with `SEMA_EC2_ICE_UDP_PORT`.
- **Listener per session.** Each session holds one port number (UDP and TCP), so the range
  bounds concurrent WebRTC sessions per relay. A second relay host and placement are later work.
- **Credential.** The relay credential is session-scoped, not attachment-scoped. CORE-04
  reattachment must assign a fresh relay and revoke the old one.
- **Relay restart.** A restarted relay loses its sessions; their media stops and the sessions
  end by idle or duration. Reconciliation then treats unknown sessions as revoked.
- **TCP reaching the worker.** Only UDP reaches the worker. TURN over TLS covers clients whose
  UDP is blocked. TLS fallback in a real browser is CORE-03e.
- No real browser and no decoded media (CORE-03e). Python suites were not run.
