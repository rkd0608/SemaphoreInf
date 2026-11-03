# ADR-002 — Two-Layer Epochs + Session Clock

Status: Accepted (2026-11-03)

## Context
Engine barge-in epochs and platform ownership fencing are different concepts; reuse would reintroduce ghost-writers.

## Decision
lease_epoch (platform, CAS-minted) strictly separate from turn_epoch (engine, relayed only); session_clock gateway-assigned monotonic per session.

## Consequences
Ghost-runner class structurally impossible; three enforcers directory/gateway/metering.

*Full rationale: docs/plan/03-decisions.md*
