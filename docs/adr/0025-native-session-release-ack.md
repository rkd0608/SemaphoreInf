# ADR-025 - Native session release acknowledgement

Status: Implemented and locally verified, 2026-11-04. GPU verification pending.

Correction: [ADR-027](0027-experimental-engine-extension.md) supersedes the terminal-as-release
assumption below. Source execution shows that the pinned engine can emit session.closed after failed
cleanup. The sidecar now requires explicit `resources_released=true`; the current unpatched image
cannot satisfy that proof. [Updated evidence](../verification/engine-release-extension.md).

The pinned vLLM-Omni duplex contract documents `session.close` followed by `session.closed` once
the engine releases the session. The matching cached pinned reference has SHA-256
`63a19795ccd2e46866a3563a1f76f738c944e870ab87315d0c63c49ff87eba83`; the versioned reference was also
checked on 2026-11-04. This is an existing documented operation, not an engine fork or state-export hook.

## Decision

- Preserve transport close for detach/fencing. Add a distinct native terminate operation that sends
  session.close and waits for session.closed for the exact native session ID. Bound time and discarded
  in-flight events. EOF, error, wrong session, timeout and event flood cannot establish native absence.
- The real runner stops its normal receive loop and fences emissions before requesting termination.
  Only a trusted agent-authorized stop with matching platform session/runner/model and a nonstale
  generation can request it. It does not renew ownership or reactivate a detached session.
- Bind native identity at readiness and reject an identity change during adoption. The parent validates
  native ID, platform identity, model, binding and authorized stop generation in the acknowledgement.
  Return the proof before transport teardown consumes the RPC deadline; the parent must still kill/reap
  the child before acknowledging stop to the controller.
- Cache positive native removal proof in the resident tombstone for idempotent retries. If the child
  died or the acknowledgement is missing, retain capacity and require an independent trusted native
  absence verifier. Killing a Python process alone remains insufficient.
- GPU history/soak probes must record native release acknowledgement and fail their overall result
  when it is absent. Keep per-session release separate from whole-device VRAM returning to zero:
  an engine can retain fixed pools; actual logical slot reuse/release must be verified on hardware.

This supersedes ADR-024's missing healthy native-stop implementation. It does not close unknown-outcome
provider discovery, crashed-worker cleanup, real state export/import/pause, allocator measurements or
integrated GPU qualification. Local protocol tests are not GPU release evidence.

Evidence: [native release verification](../verification/native-session-release.md).

Primary contract: [v0.32.0 duplex event catalogue](https://docs.vllm.ai/projects/vllm-omni/en/v0.32.0/serving/realtime_duplex_api/#server-to-client).
