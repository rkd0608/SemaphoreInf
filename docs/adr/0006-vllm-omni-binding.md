# ADR-006 — vLLM-Omni Binding Contract

Status: Accepted (2026-11-03)

2026-11-04 update: [ADR-027](0027-experimental-engine-extension.md) supersedes the blanket no-fork
restriction for user-authorized experimental engine-extension development. Sidecar boundaries,
immutable pins and conformance requirements remain. No upstream publication or paid GPU run is implied.

2026-12-08 update: [ADR-136](0136-first-party-realtime-engines.md) narrows this ADR. First-party
engines (Plan 33) may fork a permissive open engine with pinned commits, NOTICE and a patch ledger;
this ADR's documented-surfaces rule still covers adapters for third-party engines.

## Context
Engine API surface moves fast; intemal APIs would pin us to their release cadence.

## Decision
Documented surfaces only (WS duplex wire, DuplexClient/Python API, deploy YAMLs); no fork, no vendored source; pinned images per adapter; conformance gate on bump; tiny marked patches pending upstream merge.

## Consequences
Engine replaceable later (NIM/TensorRT/custom).

*Full rationale: docs/plan/03-decisions.md*
