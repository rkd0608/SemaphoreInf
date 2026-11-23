# R7 retry4 Nebius worker creation was denied

2026-11-23. This result supersedes the unresolved worker-creation diagnosis in
[the retry4 starvation plan](r7-retry4-starvation-plan-20261123.md).

The controller requested Nebius GPU workers for `s5-20261123-2128-bb14`.
Nebius authenticated `nebius-controller-sa` and denied
`nebius.compute.v1.InstanceService/Create`. Across all 22 audit pages for the run
window, 2,163 create events matched the exact controller identity and cluster
label. All 2,163 returned `PERMISSION_DENIED`. They carried 2,163 distinct
allocation labels, from 21:55:52 to 22:32:19 UTC. The project operation list had no
operation matching the run. GPU echo timed out waiting for the resulting slot.

The [redacted audit summary](../../dist/r7-session-20261123-retry4/run-r7/provider-create-audit-summary.json)
contains a representative complete event with sensitive fields removed. Its
response is `status_code=PERMISSION_DENIED`, `error_message="permission denied"`.
The authorization object exposes no policy decision. The rejected request used
`gpu-l40s-a / 1gpu-8vcpu-32gb`, retained image `computeimage-e00w6ne605nmhcha4m`,
the run's security group, and attached `nebius-worker-sa`.

The successful retry4 bake audit shows an operator create with the same GPU preset
and no attached service account. The bake therefore exercised a different
authorization path. A read-only membership and permit inventory shows
`nebius-controller-sa` in the tenant `editors` group with `editor` and
`mysterybox.payload-viewer`. The worker account is in `semaphore-registry-pullers`
with the registry's `viewer` permit. These are current grants. The specific check
that denied this create is unknown. Nebius documents VM creation and scoped
roles in its [Compute guide](https://docs.nebius.com/compute/virtual-machines/create)
and [role reference](https://docs.nebius.com/iam/authorization/roles).

The in-flight allocation view excludes rejected creates, and the harness only
captured selected placement phrases that omitted `nebius worker create failed`.
The legacy single-profile controller retried each refusal on later scale passes
with a fresh allocation ID. Its bare run label also escaped the placement-only
inventory filter. A separate post-run read-only inventory in the exact project
checked both label forms across all pages and found no retry4 instances or disks.

## Separate defects corrected locally

- A single selected profile with a placement store now uses the fleet path. This
  applies the catalog's one-worker cap, records the placement and stages the
  per-placement bundle and image before creation. Single profiles without a
  placement store still use the single controller. The controller's analytics
  shipper and budget loop also run on the fleet path.
- Failure snapshots now retain the controller's supervisor status and relevant
  provider-create, scale, reconciliation and placement messages before teardown.
- Nebius worker capture and teardown cover bare and fleet cluster labels and
  reject a listing with an unconsumed page.

The archived gpu-echo spec and image proof were replayed through the real Go
allocator with a disposable PostgreSQL 17 database and a recording fake provider
and placement store. The old path allocated with an empty catalog placement and
no copy. The fleet path first started the copy and allocated only after its
record existed, with `catalog_placement=nebius-l40s`. Both paths could reach a
provider create locally. This isolates the live denial from the separate routing
defect. The replay, focused Go tests, 108 Python tests (1 skipped), Ruff and
whitespace checks passed. The temporary database stopped and the local job was
settled. Hosted worker enrollment and serving are still open.

## Next gate

Ask Nebius to resolve the exact denied action and resource from this request:

- Service and method `nebius.compute.v1.InstanceService/Create`
- Time `2026-11-23T22:32:19.937077145Z`
- Request `936e748b-4460-45a6-bd9c-fba9b2f6d166`
- Trace `0bf7a2335d0ae2f98bc4801e88c7c4d0`
- Project `project-e00grpdppr00rfn67esey8` (`eu-north1`)
- Caller `serviceaccount-e00txs1ygf4hhjpqxr` with an attached worker identity of
  `serviceaccount-e00cr8zx214mm31x8b`

Use the provider's identified action to prepare a scoped access change if needed.
Then validate one exact controller-identity worker launch, including the attached
worker service account, and verify cleanup before preparing a full R7 suite.
Any paid check needs fresh approval. The original packet remains evidence of the
failed run. Source changes need a fresh release and an explicit check of whether
the prior bake's worker pins can be reused. No access policy or paid resource was
changed during diagnosis. The ledger remains $464.309999 in reservations.
