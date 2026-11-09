# S4.1 evidence: one-provider replica allocator and ownership (2026-11-08)

- **Task:** plan 13 S4.1. The user started it explicitly ("no start with s4"); S3 stays open
  and is not waived.
- **Design:** [ADR-059](../adr/0059-replica-allocator-ownership.md).
- **Spend:** CPU and fake provider only. No cloud, no GPU.
- **Result: PASS** for the S4.1 contract.

## What was built

- **Schema:** [0006_app_allocations.sql](../../infra/migrations/0006_app_allocations.sql) adds an
  ownership ledger with seven states (`intent`, `running`, `unknown`, `terminating`,
  `terminated`, `failed`, `absent`) and an `orphan` flag. It also adds the fenced `controller`
  member kind.
- **Code:** `pkg/directory/appdir/allocator.go`, inside the ADR-001 directory boundary:
  - a `Provider` interface: Create (one call per allocation, tagged with its allocation ID), List
    by cluster tag, and idempotent Terminate;
  - an `Allocator` with `Allocate`, `Release`, `Reconcile` and `Allocations`;
  - provider errors other than `ErrNotCreated` are ambiguous by contract.

## Contract tests

`allocator_test.go` runs against real Postgres with a fake provider that produces every outcome.
It passed 3 times in a row, under `-race`.

| Required by plan 13 | Test | Result |
|---|---|---|
| Create success, then release and confirm | `AllocateReleaseAndConfirm` | Running, then **terminating until the provider confirms**, then terminated. Exactly 1 create |
| Create failure | `DefiniteCreateFailureFreesCapacity` | `failed`; capacity freed only for a *definite* failure |
| Ambiguous create | `AmbiguousCreate…ResolvedOnlyByObservation` | `unknown`. **Counts against `max_replicas`, never re-created** (creates = 1 per allocation). It is adopted when the listing shows it, and becomes `absent` only after the grace period when it never appears |
| Controller restart | `ControllerRestartFences…` | The old controller is fenced (`ErrFenced`). The new one resumes from the ledger and adopts the unknown allocation |
| Late or duplicate results | `DuplicateAndLateResults…` | A provider-side duplicate is adopted as an orphan and terminated, leaving only the owned resource. A create reply that arrives after reconciliation already adopted the row is a no-op |
| Failed termination | `FailedTerminationStaysVisible…` | Release reports the failure. The row stays `terminating`, still **counts against capacity**, and is retried until the provider confirms |
| Unknown resource carrying our tag | `TaggedResourceWithoutLedgerRow…` | Recorded as an orphan, terminated, and visible in the ledger |

**Every resource created has exactly one ledger row and a cleanup path.** Allocations in an
uncertain state (`unknown` or `terminating`) keep their ownership and cost visible.

## Regression

- Earlier store tests pass.
- The full S2/S3 process test (crash scenarios plus customer flow) was rerun after the `Join`
  change: all 27 tests and subtests pass in 118 s, with zero labelled containers left.
- Full `go vet ./...` and `go test -race ./...` pass.
- golangci-lint is clean on the S4.1 files.

## Limits

- **Fake provider only.** The concrete Modal adapter, mapping Create/List/Terminate onto
  sandboxes with tags, is S4.2/S4.5 work. Real provider behaviour (list consistency, tag
  semantics, termination latency) is unproven.
- **Not yet wired in:** nothing calls `Allocate` yet. Desired counts and demand scaling are S4.3.
- **No reconciliation loop:** reconciliation is a callable pass. Its periodic loop and lease
  renewal belong with the S4.3 controller.
