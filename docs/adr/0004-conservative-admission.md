# ADR-004 — Conservative-Then-Learned Admission

Status: Accepted (2026-11-03)

## Context
Overpacking without data violates no-silent-degradation; engine-native posture is reject-first.

## Decision
alpha=0.80 memory budget; reservations from measured p95 of M_session(t); logistic frontier from CH traces re-fits alpha per model.

## Consequences
Gate B measured vs dedicated runner AND naive-alpha baseline.

*Full rationale: docs/plan/03-decisions.md*
