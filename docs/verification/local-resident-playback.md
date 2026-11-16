# Local resident WebSocket playback accounting

2026-11-16. The stateful CPU runtime in `TestPgResidentWebSocketDetachAndSettlement`
exercised [ADR-079](../adr/0079-resident-websocket-playback.md) through real
WebSockets, mutual-TLS worker ingress, two durable gateways and PostgreSQL.

| Check | Observed result |
| --- | --- |
| Independent frontiers | The runtime generated three units and sent two. A simulated player acknowledged the first unit. The trusted detach exchange carried accepted-through 2, played-through 1 and generated-through 3. |
| Attachment fencing | The gateway ignored an acknowledgment beyond the accepted prefix, one that skipped the first unit, and one from another attachment epoch. |
| Recovered context | The runtime discarded the two unplayed units before confirming detach. A distinct input after reconnect on the same worker generation produced `value:played/followup`. Both attachments settled one usage row. |
| Incomplete receipt | When the detach response omitted the generated frontier, the gateway ended the session and drained the replica without exposing reconnect grace. |
| Gateway loss before detach | A gateway epoch change while the first attachment was open settled exactly one `gateway_lost` row, drained the original replica, and refused resume. |

The focused race run passed and also exercised the browser WebRTC detached rollout and
opaque WebSocket compatibility. The first full parallel race run passed the resident
packages but reported HTTP 503 in `TestDockerWarmPoolScalesAndPreservesPinnedSession`.
That test passed three isolated race runs at its original timeouts. Then
`go test -p 1 -race -count=1 ./...` and `go vet ./...` passed with PostgreSQL, MinIO,
Docker, Chrome, and the compiled CLI at base `1ad39ceb6821` plus the working-tree changes.
All wrappers confirmed cleanup.

The simulated player exercises the acknowledgment contract. Real-workload playout
verification belongs to REL-01, and opaque WebRTC media uses the resident lifecycle
without tagged playback accounting.
