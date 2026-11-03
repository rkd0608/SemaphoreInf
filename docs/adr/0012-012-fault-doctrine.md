# ADR-012 — Fault-Tolerance Doctrine

Status: Accepted (2026-11-03)

## Context
Partial failure is the norm; silent degradation is the enemy.

## Decision
Fence everywhere; idempotent everywhere; bounded blast radius; fail-fast-with-reason; IO caps; gray-failure watchdog; reject-before-degrade.

## Consequences
Every F-row maps to a chaos test asserting I1-I6.

*Full rationale: docs/plan/03-decisions.md*
