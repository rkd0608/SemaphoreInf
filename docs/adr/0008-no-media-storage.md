# ADR-008 — No User-Media Storage in MVP

Status: Accepted (2026-11-03)

## Context
Storing media creates retention/privacy surface orthogonal to the moat.

## Decision
Media relayed E2E; only telemetry, control events, encrypted snapshots stored.

## Consequences
Region loss => honest session.lost; aligns with D3.

*Full rationale: docs/plan/03-decisions.md*
