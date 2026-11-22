# Local R6 rehearsal (multi-cloud), 2026-11-22

Local stack only: one controller over two placements of local workers standing in for two
clouds (`aws-sim` as `local-aws`, 23000 µ$/h; `nebius-sim` as `local-nebius`, 30000 µ$/h; cap 2
each; a file switch makes a placement refuse with a definite capacity refusal). Not staging
evidence. Workloads: `infra/localstack/multicloud.py`, plan [22-r6-plan.md](../plan/22-r6-plan.md).

| Run | Result |
|---|---|
| 20261122-0551-a807 | every MC workload failed before acting: `require` knew only fault names (`unknown capabilities ['placements']`). Fixed: fleet features `target.FEATURES`; test added |
| 20261122-0553-0885 | not exercised: the browser sign-in was not approved (320 s per workload) |
| 20261122-1105-1cf9 | MC-01 7/7, MC-03 7/7, MC-06 6/6 pass; MC-02 and MC-04 failed on the checks, not the platform: the controller logged "placement refused a worker; trying the next" and kept the refused attempt as a `failed` allocation (nothing created, no slot held); the checks counted it as a worker. Fixed: only created workers count (`failed`/`absent` excluded); MC-03 stays strict; test with these rows |
| 20261122-1120-d15a | **every gate passes**: MC-02 8/8 (refusing placement creates nothing; the worker starts on the other in one intent), MC-04 8/8 (caps hold; the cooled placement is used again after its 2-minute cool-down), MC-01 7/7, MC-03 7/7, MC-06 6/6; teardown verified |
| 20261122-1240-f125 | first run with a MinIO-backed MC-05: MC-01 7/7, MC-03 7/7, MC-04 8/8, MC-06 6/6 pass; MC-02 failed because a copy still running was reported as a placement block; MC-05 failed on a missing local operator read (`placement_copy_of`). Fixed: a running copy is a startup wait, not a block (only a failed copy records one), and the local target exposes the operator copy read |
| 20261122-1250-531a | **every gate passes**: MC-01 7/7, MC-02 8/8, MC-03 7/7, MC-04 8/8, MC-05 8/8, MC-06 6/6; MC-05 ran a worker on the simulated Nebius placement, which kept its own versioned MinIO bucket and registry repository, and the worker ran the platform-verified digest from that copy; teardown verified |

MC-05 now runs locally: the simulated Nebius placement has a second versioned MinIO bucket
(`sema-local-artifacts-nebius`) and its own repository in the local registry, so the same
placement-copy path used on staging is exercised without Nebius. The staging gate still needs the
real Nebius object store and registry.
