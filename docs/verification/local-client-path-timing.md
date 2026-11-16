# Local client and path timing

2026-11-16, first OPS-06 slice under [ADR-083](../adr/0083-client-and-path-timing.md).
Add these fields to the existing WebSocket echo workload to opt in:

```json
{
  "direct_websocket_url": "ws://127.0.0.1:9001/echo",
  "profile": {"arrival": "fixed", "seed": 9},
  "probe": {
    "echo_timing": true,
    "media": [{"text": "echo"}],
    "cadence_ms": 100,
    "first_media": {"text_contains": "echo"}
  }
}
```

This is a fragment for a complete workload. Run the same echo fixture and stimulus
on both paths. The direct URL is optional and only accepts numeric loopback WS.
The client reports exact echo and immediate peer RTT; the operator can scrape
`semaphore_gateway_upstream_upgrade_seconds` on the private gateway metrics port.
`direct_websocket` records each direct attempt, generator status, expected pair count,
matched observations and the distribution of platform-minus-direct differences.
Generator saturation suppresses paired differences.

**Local observations.** A loopback gateway and worker fixture injected 55 ms before
upstream upgrade, plus 110 and 230 ms of additional delay on tagged echoes. The gateway
histogram measured the two delayed upgrades. Exact-pair deltas recovered the two
response delays within the declared test tolerance, even though an earlier decoy
matched the normal useful-output predicate. Gateway pong RTT stayed separate.
Neither the upstream app nor the direct fixture received the platform credential.

The compiled Chrome load run measured selected-pair RTT and mean presented fixture
frame intervals on both sides of a fresh reconnect through local TURN UDP; one
request-to-useful replacement observation appeared separately. Go vet, focused race
tests, the browser test against disposable PostgreSQL and Docker, and the simulated
W0 join and missing-echo rejection passed. Cleanup was verified. W0 packaging opts
in to exact echo and the join preserves present client measurements by transport.

The gateway histogram measures handshakes, and the browser statistic covers the
whole selected ICE path. Matched WebRTC interaction and direct-path comparison,
hosted overhead with a quantified uncertainty budget, and separately bounded
TURN legs remain open. This is local fixture evidence; no AWS run was launched.
