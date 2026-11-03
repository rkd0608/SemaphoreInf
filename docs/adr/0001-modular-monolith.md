# ADR-001 — Modular Monolith Control Plane

Status: Accepted (2026-11-03)

## Context
5+ microservices at MVP scale (<50 GPUs) add distributed-transaction cost right where correctness is hardest.

## Decision
One Go binary (sema-cp) with hard package boundaries; gateway + agent are the only separate deployables.

## Consequences
Later extraction is mechanical; boundaries CI-enforced (depguard).

*Full rationale: docs/plan/03-decisions.md*
