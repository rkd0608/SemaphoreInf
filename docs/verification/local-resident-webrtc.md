# Local resident WebRTC continuity

2026-11-16. [ADR-078](../adr/0078-webrtc-resident-reattach.md) ran against real PostgreSQL,
two local gateways, mutual-TLS worker ingress, the TURN relay, Chrome and a Docker CPU
video fixture. Browser requests used the reference client.

| Check | Observed result |
| --- | --- |
| Retained app state | Chrome initially decoded red and sent `retain:blue` through the data channel. After the gateway dropped only the signaling TCP connection, the second peer decoded fresh red. Its distinct `followup` command used the saved color and produced decoded blue. |
| Exact identity and relay fence | Gateway B attached the original session and worker generation at epoch 2. The first relay reported positive bidirectional media traffic and confirmed closure before the resume request. The replacement used a different TURN ID and resume grant. Chrome reported a relay-based UDP path. |
| Competing credentials | Resume returned 409 while the first attachment was open. A stale release could not settle the detached row. After admissions paused, two requests raced the same resume grant and one received 401. |
| Settlement | An organization end waited for the replacement relay to close. PostgreSQL recorded one usage row, zero held slots, and `ended_by_org`. A subsequent resume returned 410. |
| Delayed relay setup | The relay control API refused an assignment delivered after revocation. |

The focused Go race run and the full `go test -race -count=1 ./...` run passed with
PostgreSQL 17, MinIO, Docker, Chrome and the compiled CLI at base `1ad39ceb6821` with
the working-tree changes. The wrapper confirmed cleanup and `go vet ./...` passed.
The WebSocket cases also passed across gateway and worker epoch changes, a bad runtime
receipt, and a grace deadline bounded by original maximum duration. The gateway shutdown
test that timed out in the preceding WebSocket full run passed in both runs.

## Detached rollout, 2026-11-16

The race-enabled browser test ran two distinct Docker CPU replicas and waited for the real
mutual-TLS gateway health probe on both. After Chrome dropped signaling and the old relay
closed, the test promoted the staged revision through the organization deployment operation.
The old replica entered drain and refused retirement while its detached session held the slot.
Chrome negotiated a new relay through the second gateway and decoded the retained-state
follow-up on the old replica's ICE address and generation. At the same time, a fresh grant
decoded frames through the new replica's ICE address. PostgreSQL pinned that new session to
the promoted revision. The resident session still settled one usage row, both clients ended,
and the old replica became eligible for retirement.

The focused race run, including the WebSocket continuity cases and gateway probe, passed
with PostgreSQL, MinIO, Docker and Chrome. Vet passed and wrapper cleanup was confirmed.
[Optional playback accounting](local-resident-playback.md) was verified on tagged WebSocket
messages. WebRTC playback acknowledgments and hosted transport and failure testing remain open.
