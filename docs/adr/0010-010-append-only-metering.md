# ADR-010 — Append-Only Metering

Status: Accepted (2026-11-03)

## Context
Billing error <0.1% must hold by construction.

## Decision
Ticks append-only, epoch-fenced, idempotent fold; dead-epoch ticks dropped+counted; price grandfathered at session start; corrections only via audit records.

## Consequences
Property tests assert reconstructed==billing.

*Full rationale: docs/plan/03-decisions.md*
