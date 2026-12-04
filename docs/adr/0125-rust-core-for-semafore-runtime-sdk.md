# ADR-125 Rust core for the Semafore Runtime SDK

Status — accepted by the user, 2026-12-04 ET. Narrows [ADR-005](0005-no-rust-triggers.md) for one
scope. Implementation follows [Plan 30](../plan/30-semafore-runtime-sdk.md).

## Context

ADR-005 kept the project on Go and Python and allowed Rust only for three platform triggers:
gateway media path, state-IO tiering and heavy relay. None of those covers a developer SDK.

Plan 29 D1–D5 drafted an agent runtime contract. It needs:
- continuous perception;
- concurrent media and token streams;
- fast and slow reasoning;
- interruption with generation fencing;
- authorized actions.

The user chose to build that runtime as one kernel, published first for Python and later for
TypeScript. The kernel must run anywhere and gain extra capabilities on Semafore.

Three reasons favour Rust for this scope:

1. **One kernel for every language.** The Python and TypeScript bindings would share one
   implementation. Without it, the interruption, fencing and backpressure semantics would be
   written twice, and the two copies would drift.
2. **Media and scheduling without the Python GIL.** Audio and video pacing, bounded queues, the
   control lane and cancellation all need to keep running while customer Python code is busy.
3. **The hot path is native code.** Realtime transport and codecs (WebSocket, then WebRTC and
   Opus) can run natively.

## Decision

Rust is allowed for the open-source Semafore Runtime SDK under `sdk/`. That covers the kernel,
protocol types, the runtime server, model providers and the language bindings.

| Element | Choice |
|---|---|
| Python bindings | PyO3 with maturin; abi3 wheels for Python 3.11 or later |
| TypeScript runtime | napi-rs, later |
| Browser client | pure TypeScript; does not depend on the Rust core |

Scope limits:
- The Go control plane, gateway, CLI and console stay Go.
- `adapters/` and `runner/` stay Python.
- ADR-005's three platform triggers keep their original gate-review process.
- The SDK is Apache-2.0, consistent with [ADR-009](0009-oss-scope.md).

The Rust serde types in `semafore-protocol` are the authority for the runtime wire protocol
(Plan 29 D2). Generated JSON Schemas are committed under `protocol/runtime/v1/`. CI fails if the
committed schemas drift from the Rust types or break compatibility. That mirrors the existing buf
breaking checks for the protobuf session protocol.

Kernel structure:
- **One deterministic `SessionReducer` per session.** It is the only writer of generation,
  context versions, task and action state, the command ledger and graph topology.
- **A stream graph for frames.** Nodes are async actors and edges are bounded channels.
- **Cycles must contain a non-blocking edge.** Blocking edges must form a DAG. A topology change
  that breaks this rule is refused.
- **Two mandatory fences.** One at client egress and one at context commit. Cancellation is
  best-effort compute saving, not a correctness mechanism.

## Consequences

- A new toolchain enters CI: a path-filtered `sdk-rust` job (fmt, clippy, tests, cargo-deny),
  an `sdk-py` job and tag-only wheel builds. The toolchain is pinned in `sdk/rust-toolchain.toml`.
- Contributors to the SDK need Rust. Platform contributors do not.
- The `sdk-py/` placeholder is retired. Its planned client becomes `semafore.client`.
- Any future Rust beyond `sdk/` still needs its own ADR or an ADR-005 trigger.
- Package names `semafore`, `semafore-*` crates and `@semafore/*` npm packages were unregistered
  on 2026-12-04. The user reserves them; publishing waits for a release decision.
