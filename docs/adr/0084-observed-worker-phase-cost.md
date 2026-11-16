# ADR-084 Observed worker phase cost

Accepted 2026-11-16 for the initial OPS-07 estimate. W0 has one successful
CPU session and one completed recycle per allocation. Use the directory clock
for the allocation intent, first admittable route, held and settled usage,
recycle and controller-confirmed termination. Before joining evidence, capture
both the recycle snapshot and the terminal allocation, and independently wait
for the provider's instance termination.

Price the half-open intent-to-terminal interval once per allocation at the frozen
hourly estimate. Assign startup, verified warm idle before the first hold, serving
during settled usage, recycle, and observed teardown. Keep the remaining gaps as
unresolved, including any tail for which the terminating boundary is absent.
Refuse mismatched, out-of-order or unconfirmed terminal evidence. Startup
milestone prices explain part of the startup estimate and must not be added to
the lifecycle total again.

These are elapsed-time estimates. Provider billing can start and stop at
different times and apply minimum charges. W0 reports an observed warm-idle
fraction as a lower bound and worker cost per successful settled minute.
Shared staging infrastructure, storage, network, concurrent surge, GPU useful
minutes, reservations and invoices require separate evidence.
