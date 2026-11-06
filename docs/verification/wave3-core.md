# Wave 3 local scheduler core — 2026-11-04

**The conservative admission and pure placement core are implemented and verified locally.**
No cloud compute was used. No deployment, real-model packing qualification or complete Wave-3
production implementation is claimed. [ADR-015](../adr/0015-conservative-placement-core.md)
records the interface and activation boundary.

## Implemented behavior

- Profile snapshots must declare a measured, pinned GPU/transport tuple. Missing or unmeasured
  profiles are rejected with stable reason codes. The actual H100 smoke profile is not registered
  as qualified capacity; synthetic test profiles are confined to tests.
- Integer memory accounting stays strictly below floor(80% of GPU memory), including existing
  reservations. Overflow, zero reservations and exact-boundary sums fail closed.
- Shape A uses measured whole-engine budgets and native session caps. Available compatible engine
  slots are reused before another container is opened; host bytes are charged once per container.
- Shape B reserves fixed model bytes plus measured session p95 for every process. Explicit isolation
  avoids native-container sharing. Non-pausable profiles require an empty, dedicated GPU.
- Placement obeys pool/zone/GPU/transport constraints, skips unhealthy/cordoned/exclusive hosts,
  validates inventory claims and rejects duplicate known session identities. Best-fit ties use
  stable host/engine IDs. Input snapshots, including nested engine slices, are never mutated.
- Plans preserve existing sessions through cordon/failure snapshots. They carry the original fleet
  revision and hypothetical new capacity claims; they cannot grant ownership or start a runner.

## Verification

Go race checks passed with a disposable local Postgres 17 instance and the actual generated-protocol
Go-to-Python process integration. The test database was stopped and removed afterward. The schema
used is the repository's existing migration. First-party coverage excludes generated bindings:

| Package | Statement coverage | Enforced floor |
|---|---:|---:|
| admission | 100.0% | 75% |
| placement | 97.6% | 85% |
| directory | 97.9% | 85% |
| gateway | 77.3% | 75% |
| agent | 78.9% | 75% |

[Coverage evidence](wave3-local.log) includes all package/function results. Metering has not yet
been implemented; its 85% floor applies when present, and this report does not claim it was tested.

Admission arithmetic is checked against arbitrary-precision reference calculations over 10,000
inputs. Deterministic placement simulations exercise 200 fleets with 40 requests each, asserting
memory/slot inductiveness and independence from host ordering. Engine-order permutation tests,
container reuse, duplicate IDs, isolation, invalid budgets and cordoned-host scenarios also pass.

Directory regressions verify unknown sessions, canceled connections and lost pools never grant or
extend authority. Recovery wire checks preserve typed playback ranges, bind client messages to the
actual session, reject malformed messages and propagate honest state-loss reasons.

The history probe also rejects premature retrieved items until the matching response terminal event.
Completed and cancelled terminal fixtures pass; failed/in-progress/wrong-item replies fail. **The
probe corrections have not been GPU-retested.** Attempt 4 remains a failed history-verification run.

All **51 Python tests** pass across adapters, bench and validation. Go build, golangci-lint,
formatter checks and repository-wide Ruff checks pass. CI now runs process integration before
coverage and enforces per-package floors; the previous coverage command's `|| true` was removed.
The coverage gate's regressions reject missing evidence and prevent a high aggregate from hiding
one package below its floor.

A local Apple M2 Pro benchmark placed a batch of 100 requests across 100 hosts in **203,165 ns/op**
(about **0.20 ms per batch**, 35 allocations). This is an in-memory Shape-B planner measurement,
not an end-to-end latency guarantee, GPU throughput result or SLO qualification.

## Reproduction

```sh
make setup-wave2
make test-placement
# With a disposable local Postgres instance provisioned:
SEMA_TEST_PG='<local-test-dsn>' make coverage
# Includes the new coverage-gate regression checks:
runner/.venv/bin/python -m pytest -c adapters/pyproject.toml adapters/tests bench/tests
# Separate pinned local validation environment:
infra/validation/.venv/bin/python -m pytest infra/validation/tests
```

## Remaining integration

The next control-plane step is a durable transaction that compares the fleet revision and commits
capacity reservations, session transition and directory epoch together before activation. Reservation
release/reconciliation, trusted profile ingestion/provenance/freshness, tenant quotas and the learned
SLO frontier are not implemented. No new create-session service endpoint was wired. Metering/billing
and SDK/CLI work also remain on the Wave-3 board.

Wave-2 GPU qualification still needs final heard-history proof, a continuous single-session soak,
measured profiles and engine pause/checkpoint capabilities. Reservations remain approximately
**$9.00 of the $9.20 approved allowance**, not verified actual billing. No further GPU run was made
or scheduled during this work.
