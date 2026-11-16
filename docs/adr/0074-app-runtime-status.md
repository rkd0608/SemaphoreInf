# ADR-074: Organization app runtime status

- **Date:** 2026-11-15.
- **Scope:** CLI-07 status for organization apps.

`sema-app app status --org <org> --name <app>` requests the runtime view of the existing
organization app endpoint with `?view=runtime`. The response retains the existing JSON
envelope and summary fields. Clients that omit the view continue to receive the summary.

- Available capacity is the free capacity of a ready replica on the active revision and
  exact spec, with a live lease and a passed gateway probe for its current generation when
  it uses worker ingress. Paused or suspended apps have zero available slots.
- The runtime view shows the active and desired revisions, artifact preparation, replica
  readiness and slot counts, and live allocations. The allocation can remain
  `cleanup_pending` after its replica is gone. Pending cleanup is counted before capping
  the instance lists at 50 each.
- The status view uses `apps:read` and exposes the same bounded recent failure metadata as
  diagnostics. App output stays on the log-authorized endpoints. Worker endpoints and
  provider details stay outside the tenant status view.
