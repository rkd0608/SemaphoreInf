# ADR-089 — Warm reuse by default; full restart and verified reset as tiers

Accepted, 2026-11-17 (user decision). Supersedes the app spec default of
`restart_after_session`. Related: [ADR-090](0090-capacity-aware-admission.md),
[ADR-077](0077-websocket-resident-reattach.md).

## Context

A replica with `recycle: restart_after_session` is torn down after every session: the
process stops, the GPU returns to its idle baseline, the container is replaced from the pinned
image, the bundle and secrets are re-checked, the app starts and passes health, and the
gateway probes the new generation. It guarantees, without the app's help, that no session sees
another's files, memory or GPU state.

The cost is a full model load per session. The first local run measured a 2.0 s p50 and 4.7 s
p95 recycle for a tiny CPU echo app; a GPU model reloads weights for tens of seconds to minutes
([run](../verification/local-steady-20261117.md)). The product's north star is useful
session-minutes per GPU-hour ([vision](../context/PRODUCT_VISION.md)), and restart time is
GPU time spent not serving. It also drives the admission refusals ADR-090 addresses.

Comparable platforms keep the model process warm. Modal reuses containers across requests
and leaves session isolation to the customer's code. Reactor keeps its models' processes
running. Neither restarts per session by default.

## Decision

Three tiers, chosen by how much the app cooperates:

| Tier | Between sessions | Isolation |
| --- | --- | --- |
| **Black box, default: `reuse`** | The process stays loaded | The app clears its own session state. The platform restarts the replica whenever a session ends abnormally. |
| **Black box, opt-in: `restart_after_session`** | Full restart, unchanged | Guaranteed by the platform |
| **Integrated: verified reset** | The process stays loaded; the adapter resets session state and the platform verifies it | Guaranteed with the app's cooperation |

1. An app spec that omits `recycle` now means `reuse`. Specs that set it keep their value.
2. In `reuse` mode the platform still restarts the replica, with no app cooperation, when:
   - the session's setup was incomplete or the handshake failed (existing behavior);
   - **the session ended abnormally**: any end other than the client closing or
     disconnecting, an idle timeout, the maximum duration, or an organization's end request.
     An app that drops the connection, a lost upstream or a gateway failure restarts.
     Unknown reasons restart: when in doubt, restart.
3. `resident_reconnect` keeps requiring `restart_after_session` and must set it explicitly.
4. `app status` already reports each replica's restart policy; documentation and starters
   state the trade-off.

## Not built in this step

- **Verified reset (integrated tier):** the adapter's reset acknowledgment and the platform's
  checks (GPU memory back near the post-load level, a fresh per-session scratch filesystem).
  It needs the session protocol work and GPU hardware to qualify.
- **Health and GPU-memory growth checks between reused sessions:** a restart when the app
  fails its health check after a session, or its GPU memory keeps growing. The idle-baseline
  sampler exists for `restart_after_session`; the post-load comparison needs a GPU.
- **Snapshot restore** for apps that can neither reset nor afford a reload.

## Consequences

- A black-box app's end users share a warm process unless the app clears state or opts into
  `restart_after_session`. This must be explicit in onboarding and the spec reference.
- Per-session recycle time disappears for most apps, so queueing and warm-capacity needs fall.
- Existing specs and the W0 fixtures set `recycle` explicitly and are unaffected.
