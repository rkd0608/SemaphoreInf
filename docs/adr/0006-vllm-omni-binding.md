# ADR-006 — vLLM-Omni Binding Contract

Status: Accepted (2026-11-03)

## Context
Engine API surface moves fast; intemal APIs would pin us to their release cadence.

## Decision
Documented surfaces only (WS duplex wire, DuplexClient/Python API, deploy YAMLs); no fork, no vendored source; pinned images per adapter; conformance gate on bump; tiny marked patches pending upstream merge.

## Consequences
Engine replaceable later (NIM/TensorRT/custom).

*Full rationale: docs/plan/03-decisions.md*
