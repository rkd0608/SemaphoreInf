# Local resident WebSocket continuity

2026-11-15. A stateful CPU app, the real worker ingress with mutual TLS, two durable gateways,
and PostgreSQL exercised [ADR-077](../adr/0077-websocket-resident-reattach.md).

| Check | Observed result |
| --- | --- |
| Retained state | The first WebSocket stored `retained-input`. The client dropped the transport. The worker acknowledged detach after its old copy loop stopped. A new connection through a different gateway sent the distinct follow-up `/followup` and received `retained-input/followup`. |
| Exact identity | The gateway returned the same logical session ID and worker generation. The attachment epoch advanced to 2 and the grant rotated. Only one of two racing requests succeeded. The previous epoch could no longer issue the runtime end command or settle the directory row. |
| Held slot and usage | Detached status exposed the reconnect deadline and one held slot. Fresh admission was refused while that slot was held. A gateway epoch change preserved the hold and produced zero usage rows during grace. The full lifecycle settled one usage row and drained the replica for recycle. |
| Deadline and explicit end | A short original maximum bounded grace. The row settled at the original expiry and the resume route returned HTTP 410. In a separate case, an authorized end request settled at its request timestamp through a different gateway. |
| Uncertain receipt | The fixture returned the wrong attachment epoch in the detach receipt. The directory ended the session and started recycle with no retained hold. |

The focused race-enabled proof passed twice with PostgreSQL. The first focused run compared
the generation returned before the replica was made ready. The test now reads the admitted
generation from the ready replica before opening the connection.

The current proof covers a local CPU WebSocket application and actual network connections.
The [2026-11-16 WebRTC verification](local-resident-webrtc.md) adds attachment-scoped TURN
and confirms the worker-loss WebSocket case. The
[playback proof](local-resident-playback.md) adds the optional acknowledged-prefix path
and gateway loss before detach. Hosted stress testing remains open.
