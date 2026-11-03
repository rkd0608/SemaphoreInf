# ADR-007 — Provider Independence via Broker

Status: Accepted (2026-11-03)

## Context
Procurement must be config, not code; multi-cloud runtime is not MVP.

## Decision
Capacity broker + providers.yaml (single source of provider names); Terraform modules per provider; pools disjoint; provider-neutral inventory.

## Consequences
Adding a provider = TF module + YAML; burst/DR without control-plane change.

*Full rationale: docs/plan/03-decisions.md*
