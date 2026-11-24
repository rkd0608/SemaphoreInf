# R7 retry7 failure: controller aborted its own in-flight worker create

2026-11-24 America/New_York (Nebius timestamps UTC). Run `s5-20261124-0128-9000`
(operator-launched from `dist/r7-session-20261124-retry7`, plan sha `ee72362d...`, one 20 USD
claim consumed; live reservation basis now 529.309999 USD, not billed spend). Environment:
**real Nebius eu-north1 + real AWS staging control plane.** Diagnosis only; no fix applied.

## What changed for the better

All previous walls are gone: image preflight, AWS infrastructure and role startup passed;
the worker VM create **API call succeeded** (no PERMISSION_DENIED — the permission fix holds
under the real suite, not only the permission test).

## What actually failed

The controller initiated the worker create at 01:52:45.838 (instance
`computeinstance-e00ycpta6p4m1xy8gn`, operation `computeoperation-e00fyeyfn1fd1t2kjh`).
0.44 s later, at 01:52:46.833, the controller recorded the worker failure
`exited_before_ready` (generation 0, no replica, phase provisioning). At 01:52:46.952 the
controller issued `DeleteInstanceRequest` (idempotency `05bfb254...`), which **aborted the
in-flight create operation**. The operation record says it plainly:

```
computeoperation-e00fyeyfn1fd1t2kjh (Create Instance)
  status ERROR: OperationAborted, aborted_by_operation_id computeoperation-e00ft1kk9cffm6wxqg
  (that id is the controller's own Delete operation, created 01:52:46.975)
```

The worker never booted: a GPU VM cannot start in 0.6 s. "exited_before_ready" is the
controller's label for an allocation that ended without a replica and without a
controller `dead` release (`pkg/directory/appdir/diagnostics.go` CASE, release_reason='').

## Why (mechanism, established from evidence + source)

- The allocation row was already ~100 s old when the create fired: the controller spent
  01:51:03-01:52:44 polling `computeinstance.list` every second (fleet reconcile cadence)
  before issuing the create.
- The fleet controller's absence grace is 30 s (`cmd/sema-app/durable.go`:
  `AbsentGrace: 30 * time.Second`). `pkg/directory/appdir/reconcile.go` marks an **old** row
  (older than grace) that is missing from the provider listing as
  `AllocAbsent`/"nothing was created" — after a by-name inspection — and the fresh-row guard
  (`if !r.old { return nil } // a create may still be in flight`) does not apply to it.
- A reconcile pass at ~01:52:46.7 ran while the create operation was still in flight; the
  instance was not yet visible (listing and/or name lookup during the 0.6 s operation
  window). The row, being 70 s past the grace, took the absent/exit path with an empty
  release reason, matching the recorded `exited_before_ready`; the release then deleted the
  VM, aborting the create.
- Consistent non-causes, verified: worker SG was created correctly at 01:44:31 bound to the
  right network `vpcnetwork-e00kskh1g1q5y9qfpq` with 4 rules; image resolution is sound
  (spec index digest `cce123...` resolves to amd64 manifest `b95327...`, identical to the
  preflight proof); quota usage 0; permission fixed (audit create event
  `245617db...` from the permission test, and this run's create was authorized=true).

## Evidence gap

The controller's own log and DB (AWS staging) were torn down with verified-empty teardown;
`worker-evidence.json` captured after termination holds no instances and no serial console
(only the security group existed at capture). The exact reconcile branch that fired is
therefore inferred from source + audit timing, not read from a controller log. Saved:
`dist/r7-session-20261124-retry7/run-r7/audit-create-delete-events.json` and
`failing-create-spec.json` (audit-derived), plus the operation record quoted above.

## Next diagnostic step (local, free)

Reproduce the reconcile race with a fake provider whose listing lags the create: an
allocation row older than 30 s whose create operation is still in flight when a reconcile
pass runs, asserting the row is NOT marked absent/terminated and the VM is not deleted while
the operation is pending. The fix direction (owner: writer + reviewer, needs user approval
as an acceptance change is not required — this is a product defect): the absence judgment
must respect an in-flight create operation (e.g., grace measured from when the create was
issued/provider_ref set, or reconcile must consult the pending operation), not only row age.
