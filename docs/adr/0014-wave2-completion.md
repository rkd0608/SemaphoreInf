# ADR-014 — Wave 2 integration and recovery boundaries

Status: Accepted (2026-11-03)

Wave 2 completes against deterministic local transports; GPU-backed conformance is a separate,
explicit gate. No fake-engine result certifies a real model or its state export capability.

- Gateway epochs come only from the directory, never from runner frames. Resume retains the
  current agent/runner identity while CAS-bumping the epoch. Resume authorization is an injected
  verifier and fails closed when absent. Rebinding the runner is acknowledged before resume succeeds.
- Each session keeps a monotonic clock across reconnects. Bounded output replay preserves original
  sequence numbers under the new ownership epoch; unheard audio is explicitly cancelled instead of
  replayed into history. Unavailable replay is reported explicitly. Buffer admission sacrifices lower
  priority traffic, but delivery preserves event sequence order. Control saturation is an error.
- The local mesh checks authority at delivery as well as enqueue. This deliberately favors correctness;
  production gRPC/watch optimization must retain equivalent fencing evidence and performance gates.
- Python consumes generated protobuf bindings. Runner emits only after lease confirmation, fences
  on expired/failed confirmation, and always parks even if checkpoint fails. A fenced checkpoint
  cannot overwrite a newer owner's snapshot. Manifest state epochs and source sequences are verified.
- The real engine binding uses the documented vLLM-Omni duplex WebSocket surface, with an explicitly
  pinned engine revision supplied by deployment. Real pause, checkpoint and heard-history support
  are never inferred from the fake engine. Unsupported operations fail with a reason.
- Metering transport is tested through an injected sink; durable ingestion/billing remain Wave 3.
  WebRTC media and GPU soak/performance qualification require GPU CI; WS is the Wave 2 local slice.
