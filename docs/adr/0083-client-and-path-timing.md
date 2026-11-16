# ADR-083 Client and path timing

Accepted 2026-11-16 for the first OPS-06 slice. Extend
[ADR-076](0076-profiled-load-and-decoded-media.md) using the existing load generators.

- A WebSocket echo fixture can opt in to a tag on the first scheduled media message.
  Measure the exact matching reply independently of the useful-output matcher.
  A WebSocket ping measures the client to its immediate peer, which is the gateway
  on the platform leg. It uses control frames and carries no app payload.
- Measure a successful upstream WebSocket upgrade on the gateway's clock. This covers
  the dial and protocol upgrade through mutual TLS worker ingress when selected. It does
  not include admission, the connected receipt, or media relay. Only fixed transport and
  route labels enter Prometheus. Signaling upgrades are distinct from app WebSockets.
- For the WebRTC fixture, keep browser admission, signaling attachment, peer readiness,
  useful output, presented frame interval and selected ICE pair RTT separate. The
  [ICE statistic](https://www.w3.org/TR/webrtc-stats/#dom-rtcicecandidatepairstats-currentroundtriptime)
  covers connectivity checks across the selected pair, including TURN when selected.
  It does not isolate individual relay legs or measure video playback delay.
- A fresh replacement reports request-to-useful time on its client clock. Planned
  downtime before the replacement request is outside this interval.
- The local direct WebSocket baseline uses the same seeded open-loop schedule against a
  numeric loopback echo fixture and receives no credential. Pair successful exact
  observations at the same arrival index and preserve missing pairs and signed deltas.
  Withhold differences if either generator was bound. The operator supplies the same
  fixture and test conditions for both paths.
- A difference describes two trials and includes their variability. Do not subtract
  unrelated percentiles, infer individual hop latencies, or report one-way numbers from
  unsynchronized hosts. Hosted comparisons must state scheduling and timing uncertainty
  and use the frozen topology, workload, load and fixture.
