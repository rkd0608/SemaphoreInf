# ADR-059: One-provider replica allocator with a durable ownership ledger

- **Status:** Accepted 2026-11-08. This is plan 13 task S4.1, which the user started explicitly
  ("no start with s4"); S3 stays open.
- **Builds on:** ADR-057 (fenced members, Postgres authority) and ADR-058 (the registry).

## Problem

Fleet scaling has to create and destroy real GPU containers through a provider such as Modal.
Provider calls fail in three different ways:
- definitely nothing was created;
- something was created;
- **unknown:** for example the reply was lost, or the call timed out.

Controllers also crash. The earlier B5 and S3 launchers solved this for single runs: register
intent before creating, never retry an ambiguous create, and check status before terminating.
The fleet needs the same guarantees permanently.

## Decision

1. **Intent first.** Before any create call, the allocator writes an `app_allocations` row in
   state `intent`, under its fenced controller lease.
   - The row's `allocation_id` is also the provider-side name and tag. A created resource can
     therefore always be matched to exactly one ledger row, even when the create reply was lost.
2. **One create per allocation, ever.** The create result decides the next state:
   - success: `running`, with the provider reference;
   - definite failure (`ErrNotCreated`, the provider guarantees nothing exists): `failed`;
   - anything else: `unknown`.

   An `unknown` allocation is never re-created. It stays visible, counts against capacity and
   cost, and is resolved only by observing the provider.
3. **Reconciliation** lists the provider's resources carrying this cluster's tag and compares
   them with the ledger:

   | Ledger row | Provider shows | Result |
   |---|---|---|
   | `intent` or `unknown` | Found | Adopted: `running`, or `terminated` if it already exited |
   | `intent` or `unknown` | Absent past a grace period | `absent`. Nothing exists, so the row needs no cleanup |
   | `running` | Gone or exited | `terminated` (unexpected exit recorded) |
   | `terminating` | Still present | Terminate is retried until the provider confirms |
   | No row (tagged with our cluster) | Found | An **orphan**: recorded, then terminated |

   Nothing the cluster created can exist without a ledger row and a cleanup path.
4. **Release** marks the row `terminating`, calls terminate, and confirms through inspection.
   - A failed termination stays `terminating`, visible and retried. It is never assumed done.
   - Terminate is idempotent.
5. **Late or duplicate results:**
   - a create reply arriving after reconciliation already adopted the row is a no-op when the
     reference matches;
   - a second, different resource for the same allocation is recorded as an orphan and
     terminated.
6. **Single controller.** Controllers are fenced members (`kind = controller`). A restarted
   controller rejoins with a new epoch and resumes from the ledger, so a stalled old controller
   cannot write.
7. **Bounds.** The non-terminal allocations for an app (`intent`, `running`, `unknown`,
   `terminating`) may never exceed `max_replicas`, so unknown ones count. Create and terminate
   calls are time-bounded.

## Scope

- **In S4.1:** the provider interface, the ledger, the allocator and reconciliation, with
  contract tests against a fake provider and real Postgres.
- **Out of S4.1:**
  - the concrete Modal adapter (S4.2/S4.5);
  - desired-count decisions (S4.3);
  - more than one provider, region or GPU class.

## Amendment, 2026-11-13 (CORE-05a)

The reconciliation table above assumed a complete listing with two outcomes per resource. For
cloud providers, reconciliation now also requires the following
([verification](../verification/local-allocator-reconciliation.md)):

- **Intent identity.** The intent row also records a request hash, the provider idempotency
  token, the launch profile and the placement. None of the four can change afterwards.
- **Complete listings.** A failed or repeating page aborts the pass, and no ledger row changes.
- **Phases.** `pending`, `running`, `stopping`, `stopped` and `terminal`. Only `terminal`, or an
  authoritative not-found from direct inspection, confirms a release. A stopped resource on a
  `running` row is terminated, because it still owns its children.
- **Absence.** An `intent` or `unknown` row needs the grace period, a complete listing and, where
  supported, a direct inspection that finds nothing. A `running` row missing from the listing is
  inspected after the grace period; before then it stays uncertain.
- **Adoption.** A resource is adopted only when it is the unique live resource for the tag and
  carries the recorded profile. Every other live resource without an owning row is recorded with
  a quarantine reason before it is terminated.
- **Children and placement.** The intent also records the reservation and the expected child
  kinds. Adoption also requires the observed placement. With a child inventory, a release or
  exit is confirmed only once no owned volume, interface or address remains. Until then the row
  holds its quota as `cleanup_pending`.
