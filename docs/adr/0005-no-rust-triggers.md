# ADR-005 — No Rust in 24-Week Plan

Status: Accepted (2026-11-03). Narrowed 2026-12-04 by [ADR-125](0125-rust-core-for-semafore-runtime-sdk.md):
Rust is allowed for the open-source Semafore Runtime SDK under `sdk/`. The platform triggers below are unchanged.

## Context
Our microseconds live in engine+network, not glue; correctness iteration speed dominates weeks 1-12.

## Decision
Go+Python only; three objective triggers pre-agreed for narrow Rust components (gateway media path; state-IO tiering; heavy relay).

## Consequences
Gateway architected for bounded swap; trigger check happens each gate review.

*Full rationale: docs/plan/03-decisions.md*
