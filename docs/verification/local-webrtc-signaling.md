# Local WebRTC signaling contract verification (CORE-03b)

On 2026-11-14 the first WebRTC contract passed locally on macOS (Docker 29.5.3, PostgreSQL 17.11)
on top of `744c860` with the uncommitted CORE-05e acceptance work in the tree. No cloud resource
was used. This is the contract and launch layer only; admission tickets (CORE-03c), scoped TURN
(CORE-03d) and real-browser media acceptance (CORE-03e) remain open.

## Contract

- **Protocol and signaling.** A WebRTC app declares `protocol: "webrtc"`. Its signaling is
  app-owned and travels as an opaque WebSocket on the app's existing `path` and `port`, through
  the same session endpoint, credential carriers, origin checks and bounds as CORE-03a. The
  durable gateway now admits such sessions ([gateway](../../pkg/directory/appdir/gateway.go));
  `http_stream` is still refused as unsupported. The platform never parses or rewrites SDP and
  media never passes through the gateway.
- **Optional spec section.** `"webrtc": {"ice_udp_port": N}` (1-65535) names the UDP port the
  app binds for ICE inside its container ([spec](../../pkg/appspec/webrtc.go)). It is accepted
  only with `protocol: "webrtc"`, is strictly decoded (unknown fields and null refused) and binds
  the digest when present. When omitted the canonical JSON and digest are unchanged; the shipped
  example digests are pinned to their pre-change values in
  [`webrtc_test.go`](../../pkg/appspec/webrtc_test.go). Env names starting with `SEMA_WEBRTC_`
  are reserved for the platform.
- **Hosted requirement.** `Spec.ValidateHosted` refuses a WebRTC spec without the section.
  Organization revisions (the hosted and local rollout path,
  [`ParseLocalOrgSpec`](../../pkg/directory/appdir/local_rollouts.go)) now accept WebSocket and
  WebRTC apps and apply it. Base-tier specs without the section still parse.
- **Launch values.** The agent supplies `SEMA_WEBRTC_ICE_UDP_PORT` (the declared port to bind),
  `SEMA_WEBRTC_ADVERTISED_ADDRESS` and `SEMA_WEBRTC_ADVERTISED_PORT` (the worker address and UDP
  port the app must advertise as its host candidate). The client uses the ICE configuration the
  platform provides; until CORE-03c/03d that is no ICE servers, so only a client that can reach
  the advertised address (local tests) connects. Hosted browsers will use relay-only TURN.
- **Publication** ([agent](../../pkg/agent/webrtc_ice.go)). An `ICEBinding` (canonical unicast
  IP, UDP port) is required exactly for specs with the section, only on the Docker launch path
  (development commands and the contained entry refuse it), and copied at construction. A direct
  replica publishes `ADDR:HOSTPORT:ICEPORT/udp`. An egress-isolated replica (prepared workers)
  publishes nothing itself: the platform forwarder publishes `ADDR:HOSTPORT:9001/udp` and relays
  datagrams to `app:ICEPORT` with one upstream socket per worker peer (at most 256, expired after
  60 s of silence), so replies return to the peer that sent them and the app still has no route
  out ([forwarder](../../pkg/agent/egress.go)).
- **Operator ports.** `sema-app agent --ice-base-port P` publishes slot *i* on UDP `P+i` at
  `--advertise-host`; `sema-app prepared-worker --ice-udp-port P` does the same for its one slot
  ([agent wiring](../../cmd/sema-app/durable.go)). Without the flag a WebRTC replica is refused
  with a clear error, and an out-of-range port range stops the agent.

## Evidence

| Test | Result |
| --- | --- |
| `TestWebRTCSectionPreservesExistingDigests`, `TestWebRTCSectionValidation`, `TestValidateHostedRequiresWebRTCSection` | pass |
| `TestICEBindingRequiredExactlyForWebRTCSection` (refusals, IPv6, aliasing) | pass |
| `TestICEPublicationArguments` (exact Docker arguments: direct, IPv6, isolated forwarder) | pass |
| `TestAppReplicaDockerWebRTCICE` with `SEMA_TEST_DOCKER=1`: a real container binds the declared UDP port; two client sockets each receive only their own echo carrying the advertised address and port, both direct and through the isolation forwarder; no container or network left | pass (job `core03b-ice-docker-1`, cleanup confirmed) |
| `TestOrgRevisionsRequireTheWebRTCSection` | pass |
| `TestPgGatewayAdmitsWebRTCSignaling` on PostgreSQL: a WebRTC app gets a signaling lease; `http_stream` is refused | pass |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent | pass (job `core03b-full-race-1`, cleanup confirmed) |

golangci-lint reports nothing in the touched files. A mutation that replaced `ValidateHosted`
with `Validate` in the organization revision gate is caught.

## Limits and next steps

- The EC2 launcher, worker security group and hosted run do not yet pass `--ice-udp-port` or
  open the UDP port; that belongs with scoped TURN (CORE-03d), which restricts peer traffic to the
  admitted worker's private IP and declared port.
- No real WebRTC peer connection or decoded media was exercised; that is CORE-03e with a real
  browser and CPU media fixture.
- The native probe stays WebSocket-only by spec rule; WebRTC replicas are gated by the
  gateway-path probe of the declared health path, which does not exercise signaling or media.
- WebRTC pinning in the CORE-05e matrix is now unblocked at the contract level and still needs
  CORE-03c attachment.
