# ADR-076 Profiled load and decoded media

Accepted 2026-11-15 for OPS-02 local load generation. This extends [ADR-062](0062-load-reliability-cost-harness.md).

- An optional workload profile seeds independent draws for arrivals, lengths and behaviors.
  Fixed, Poisson and burst profiles dispatch against absolute planned times. The generator reports
  a skipped arrival when its own concurrency cap is full. Files without a profile keep the
  earlier backpressured schedule and tenant API.
- Organization runs mint a separate one-use grant per attempt and read the scoped usage export.
  The existing half-open export windows can be subdivided when the endpoint reports too many
  rows. An end receipt matches by session ID. A WebRTC admission abandoned before signaling
  requires an unconnected receipt with zero usage.
- The WebSocket probe matches useful app frames after its first input. The WebRTC probe uses
  Chrome and the reference client's app-owned signaling hooks with the CPU video fixture.
  It observes decoded pixels and tracks color changes after data-channel controls. The report
  records admission, signaling attachment and peer readiness separately. The browser receives
  only one-use grants over the local driver and contacts the gateway directly for the session.
- A planned WebSocket abandon closes before probe input. A planned WebRTC abandon skips
  signaling after admission. An optional WebRTC cohort attaches 25–29 seconds after admission.
  A planned reconnect stops after half the drawn serving duration, waits the declared delay, and
  spends the remaining duration on a fresh attempt. Each attempt has its own session ID and
  settlement. Replacement reports base-tier state loss. Same-session resume belongs to CORE-04.
- Reports aggregate p50, p95, p99, maximum and sample count. Denied demand uses planned duration
  on refusals. Admitted failures use the planned duration less observed healthy media coverage.
  Planned abandons and successful planned drops stay outside the success-rate denominator.
  Generator skips, CPU above 70% of Go's CPU capacity, or p99 send lateness above 10 ms mark
  a generator-bound run. Scheduling delays use millisecond buckets capped at one second.
  Chromium CPU uses the operating system's process accounting. Browser event-loop timing also
  contributes to the generator measurement.
- The allocation-ledger estimate continues to include warm and failed capacity. Storage,
  egress, phase-level provider charges and invoice reconciliation belong to staging evidence.
