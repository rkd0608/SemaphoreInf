# ADR-003 — Adapter Spec Superset of Engine Caps

Status: Accepted (2026-11-03)

## Context
Engine capability schema exists but lacks persistence knobs.

## Decision
ModelProfile = engine caps + binding mode + persistence knobs + policy + economics; never branch on model names.

## Consequences
Gate D becomes suite-passing, not code review.

*Full rationale: docs/plan/03-decisions.md*
