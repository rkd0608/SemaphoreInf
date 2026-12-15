# ADR-130 — Ready means streamable: app-declared warm-up for hot slots

Status — direction accepted by the user, 2026-12-05 ET ([Plan 31](../plan/31-scale-and-robustness.md)
M3). The HTTP-path form is locally implemented December15; real-model/hosted qualification
remains open. A command-form hook is not implemented.

## Context

The user asked for "hot VRAM slots": pre-warmed containers with the model in GPU memory, CUDA
graphs compiled and session buffers allocated, so that a WebRTC or SIP handshake claims a slot
atomically and streams at once, with assignment under 50 ms.

What exists:
- ADR-089's `reuse` default keeps the model process loaded between sessions.
- Slot assignment in-region is ~17 ms p50 (admission + fence, Phase 2b), already under 50 ms.
- A replica becomes admittable when its health path answers through the gateway. A health
  check can pass before the app has compiled graphs or allocated buffers, so the first session
  may pay for that work.

What does not fit: compiling CUDA graphs and allocating buffers happen inside the customer's
container. Doing it ourselves would need model-specific platform code, which ADR-056 forbids.
SIP is not a supported transport (WebSocket, WebRTC, HTTP streaming are).

## Decision

1. **An optional `warmup` in the app spec**: an HTTP path (or command) the agent calls after
   health passes and before the replica is admittable. The app does whatever makes it ready to
   stream (graph capture, a dummy generation, buffer allocation) and returns success.
2. **A replica is admittable only after warm-up succeeds**, then the gateway probe. Warm-up time
   is recorded as its own cold-start step (ADR-109).
3. **The snapshot (ADR-127) is taken after warm-up**, so restored replicas are already hot.
4. **Hot-slot count is a capacity setting, not a constant.** `min_warm` and the warm host pool
   are sized per app from Plan 28 R3 cost-vs-wait curves; warm waste is reported.
5. **SIP is out of scope here.** A telephony edge needs its own ADR if customers ask for it.

## Gates

- With warm-up declared, first-session time to first output equals the steady-state value
  within noise on a hosted cohort.
- Warm-up failures keep the replica out of admission and are reported with their cause.

## Consequences

- Apps that declare nothing behave as today.
- Assignment latency targets move to ADR-126 (worker-local claim, target <5 ms).

## HTTP hook contract, December15 implementation

`warmup: {"path":"/warmup", "timeout_s":30}` is optional and revision-bound. Omission
preserves existing canonical specs. The trusted agent sends one empty POST to the app's own
loopback port after health, before readiness; only synchronous200/204 is success. It follows
no redirects or proxies and never publishes the response body. The timeout must fit the health
startup budget and caller deadline. Initial health and warm-up share that startup budget;
recycle retains its existing combined startup plus90s stop/release deadline. Startup and restart run it once per fresh process;
`reuse` does not repeat it for each session. The existing recycle stop/release allowance remains.

The hook must complete its app-owned compilation/dummy generation and leave clean pre-session
state before returning. A hook that merely returns success does not establish model readiness:
the hosted first-useful-output gate above still judges the actual workload. A rejected, timed-out
or cancelled warm-up keeps the replica unready and stops/verifies the process. Failure or uncertain
cleanup never releases capacity. The existing ledger records `application_warmup` separately
from process startup, for cold starts and restart/recycle. HTTP readiness is rechecked afterward.
No snapshot support or performance guarantee is implied by this implementation.
