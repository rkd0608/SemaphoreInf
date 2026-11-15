# Local real-browser WebRTC media acceptance (CORE-03e)

On 2026-11-14 a real Chrome (157.0.8103.52, headless) received decoded video from a CPU media
fixture container through the platform's scoped TURN relay, locally on macOS (Docker 29.5.3 with
the containerd image store, PostgreSQL 17.11). This was on top of `3a11b3d` with the
uncommitted CORE-03c and CORE-03d work. No cloud resource was used. Hosted and EC2 media remain
open.

## Fixture

[`apps/fixtures/webrtc-media`](../../apps/fixtures/webrtc-media/main.go) is an ordinary
customer app built on pion/webrtc (`github.com/pion/webrtc/v4` v4.2.26, test fixture only). It
has app-owned WebSocket signaling on `/signal`, one VP8 video track and a `control` data
channel: `red` or `blue` switches the stream between two pre-encoded 64×64 VP8 clips
(`red.ivf`, `blue.ivf`, made with ffmpeg and libvpx and embedded). It runs ICE lite on
`SEMA_WEBRTC_ICE_UDP_PORT` and advertises only `SEMA_WEBRTC_ADVERTISED_ADDRESS:PORT`. It never
starts connectivity checks, so it also works behind the egress-isolated forwarder, which
returns datagrams only to peers that sent first. With `MEDIA_OUTLIVES_SIGNALING=1` it keeps
streaming for 30 s after signaling closes, so only the platform can stop media when a session
ends.

## Acceptance

[`TestPgBrowserWebRTCMediaThroughTheScopedRelay`](../../pkg/directory/appdir/browser_media_test.go)
(`SEMA_TEST_BROWSER=1 SEMA_TEST_DOCKER=1`, PostgreSQL) builds the fixture for the Docker host
and runs it as a digest-pinned image through the platform's replica launcher
(`agent.NewAppReplica` with an `ICEBinding`). It then registers the replica as an organization
WebRTC app and starts the durable gateway with the real relay and its control API. Chrome loads
[the test page](../../pkg/directory/appdir/testdata/webrtc_media.html) from another origin
(configured in `AllowedOrigins`) and runs these steps:

1. `POST /v1/apps/media/webrtc-sessions` with a session grant (201, relay-only policy).
2. An offer gathered with the session's ICE configuration. It contains relay candidates only.
3. Signaling over `sema-attach.<ticket>`, then an answer from the fixture.
4. Decoded red frames read from a canvas, then `blue` over the data channel, then decoded blue
   frames.
5. `getStats`: the selected local candidate is relay-based (`relayProtocol` and the TURN URL),
   and the remote is the worker's published ICE address.
6. Ten seconds of quiet signaling (twice the 5 s idle bound) while media flows.
7. Closing signaling, then counting decoded frames.

| Case | Result |
| --- | --- |
| Direct Docker publication, TURN over UDP | pass: red then blue decoded, relay over UDP, signaling open after 10 s quiet with 100 frames decoded, 0 frames after the end |
| Egress-isolated forwarder (the prepared-worker network), TURN over UDP | pass, same observations |
| Egress-isolated forwarder, TURN over TLS only (the fallback when client UDP is blocked) | pass, relay protocol `tls` |
| After each run | relay closed with peer bytes in and out, `relay_revoked_at` recorded, one usage row, an end reason recorded |
| Mutation: no relay revocation at release | caught: Chrome decoded 20 more frames after the session ended (job `core03e-mut-1`) |

Jobs `core03e-browser-3` and `core03e-browser-4`, cleanup confirmed. The job wrapper now also
removes `semaphore.verification=core03e-media` containers and networks and any test Chrome
profile process.

The full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent passed
afterwards with the browser test gated off (job `core03e-full-race-1`, cleanup confirmed).

**Candidate type.** Chrome reports the selected local candidate as `prflx`, not `relay`, while
also reporting `relayProtocol` and the TURN URL. Those are set only for relay-based candidates.
Docker's port mapping rewrites the source address the worker sees, so the worker's answer names
an address Chrome did not gather, and Chrome labels the same relay-based candidate
peer-reflexive. The page offers relay candidates only, and the relay's own counters show the
media, so the test asserts a relay base and protocol rather than the literal label.

## Coverage of the CORE-03e list

| Item | Where |
| --- | --- |
| Decoded media responds to a control; relay selected | this test |
| UDP and TLS fallback | this test (TLS-only ICE; actual UDP blocking was not simulated) |
| Quiet signaling; old relay stops forwarding; usage reconciles | this test |
| Origin, ticket expiry and replay; abandoned attachment | gateway and PostgreSQL tests in [local-webrtc-admission.md](local-webrtc-admission.md) |
| Direct and cross-worker denial | relay tests in [local-scoped-turn.md](local-scoped-turn.md) (exact peer `IP:port`; the browser offers no host candidates) |
| Maximum lifetime | CORE-03a proxy bound and relay self-expiry |
| Relay loss mid-session | **not covered** |

## Limits

- Loopback only: the relay, the page and the published worker port are on 127.0.0.1. Chrome
  accepted the self-signed relay certificate because of `--ignore-certificate-errors`. A
  hosted run needs a real certificate and a public relay address (CORE-03d remaining).
- Video only. Audio and a bidirectional media echo were not exercised.
- Relay loss mid-session, actual client UDP blocking, and two concurrent browsers were not
  run.
- The test needs Docker's containerd image store, so a locally built image is runnable by
  digest. `sema-webrtc-media:test` is left as a local image between runs.
