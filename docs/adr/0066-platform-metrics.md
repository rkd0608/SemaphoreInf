# ADR-066: Platform metrics (OPS-04)

- **Status:** Accepted 2026-11-14. Blueprint item OPS-04, first item of the STAGE build order
  (user: "Yes, start OPS-04").

## Decision

1. **Format and library.** Services expose Prometheus text exposition through
   `github.com/prometheus/client_golang` v1.24.1 (released 2026-07-24). v1.25.0 was refused:
   it requires Go 1.26 and newer `golang.org/x` modules, which would have changed the project's
   toolchain; v1.24.1 needs Go 1.25.0 and nothing newer than the modules already pinned. The
   format is read by any staging metrics store (Prometheus, Amazon Managed Prometheus, the
   CloudWatch agent). Each process builds its
   own registry; nothing registers on the library's global default registry.
2. **Separate private listener.** `--metrics-listen ADDR` serves `GET /metrics` only. It is off
   by default, and accepts only a loopback or private IP literal with a port, like the relay's
   control address. Metrics never share the public gateway or API listener.
3. **Bounded labels only.** Labels carry fixed platform codes: transport, admission outcome,
   setup stage, end reason. No organization, app, revision, replica or session identifier is
   ever a label. Unknown codes map to `other`. Per-app and per-organization views come from the
   ledgers and usage, not from metrics.
4. **Model-agnostic timing.** The gateway times what it can see of any app without parsing its
   protocol:
   - `first_app_message`: connected → first app-to-client message;
   - `first_response`: first client-to-app message → the next app-to-client message;
   - `max_app_gap`: the longest gap between consecutive app-to-client messages, observed when
     the session ends (trailing silence is not counted: the gateway cannot tell a finished
     answer from a stall).
   Whether a message is *useful* output needs the app's own declared matcher; that belongs to
   INTEL-01 and is not claimed here.
5. **Process health on every role.** Each metrics registry includes the Go runtime and process
   collectors (memory, goroutines, file descriptors), which the soak tests use for leak checks.

## Slices

1. Foundation (`pkg/metrics`), `--metrics-listen` on the durable roles, and gateway admission,
   setup, live-session, end-reason and timing metrics.
2. Controller: allocation states and create outcomes, quota refusals, reconciliation results,
   cleanup lag, ready and warm-idle slots, startup and recycle phase durations, stale-owner
   refusals.
3. Relay and worker agent (relay sessions, ports, bytes; GPU baseline and recycle), usage drift,
   correlation IDs in logs, and alert rules (authority loss, stalled teardown, failure spikes,
   settlement drift).

All three slices passed locally on 2026-11-15. OPS-04 is checked only when its remaining items
land with the blueprint items they depend on: reconnect and state-loss counts (CORE-04), GPU
health on workers (CORE-02c), useful-output matching (INTEL-01), and request IDs on every API
route. See [slice 3](../verification/local-relay-agent-alert-metrics.md#what-ops-04-still-lacks-and-why).
