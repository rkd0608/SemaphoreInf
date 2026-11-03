# ADR-011 — Playback Ledger + History Commit

Status: Accepted (2026-11-03)

## Context
RFC #3745 leaves history-commit open; server-sent != user-heard.

## Decision
Playback ledger binds chunk -> played range via playback.ack; resume context committed(heard) only; unplayed remainder cancelled.

## Consequences
Differentiating continuity guarantee; differentiates us on integrity.

*Full rationale: docs/plan/03-decisions.md*
