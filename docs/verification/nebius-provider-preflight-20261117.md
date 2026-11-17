# Nebius worker profile preflight

2026-11-17. First implementation slice of [PROV-08](../adr/0088-nebius-second-provider.md).

Use a configured local Nebius AI Cloud CLI session and a staging project.
The command issues project, platform, and subnet reads. With `--instance`
it also verifies the independently reported running VM and its private
interface. It emits an evidence record without the access token or raw
provider replies.

```sh
python3 infra/validation/nebius_preflight.py \
  --project "$NEBIUS_STAGING_PROJECT" --region eu-north1 \
  --subnet "$NEBIUS_STAGING_WORKER_SUBNET" --worker-profile cpu
```

Repeat with `--worker-profile h100` to verify the exact advertised
single-H100 preset in the project. Capture the JSON with the prospective run
record. Its verdict is scoped to the catalog and resource metadata. Available
quota, available capacity, enrolment, actual TCP and UDP reachability, and
verified teardown each have separate live checks.

## Live read-only verification

The signed-in staging project reported `ACTIVE` in `eu-north1`. The
provider confirmed ownership of its default subnet. The complete
project-scoped platform list contained both pinned worker shapes:

| Worker | Platform and preset | Observed resources |
| --- | --- | --- |
| CPU | `cpu-d3/2vcpu-8gb` | 2 vCPUs, 8 GiB RAM, no GPU |
| H100 | `gpu-h100-sxm/1gpu-16vcpu-200gb` | 1 GPU, 16 vCPUs, 200 GiB RAM |

The two profile checks passed at 13:19 UTC on November 17. The live
CLI exposed project state as `status.project_state`. It also returned
platform records owned by the region's public catalog. The checker
now verifies membership by using the complete project-scoped platform
list, while requiring the subnet to belong to the selected project.

The tenant capacity advisor reported fresh availability for the
single-H100 preset in four fabrics, with an on-demand limit of eight
and available counts of four or eight per fabric. These counts describe
one point in time. They are not additive, a reservation, or a launch
result. The project quota listing exposed the exact H100 quota type
without a numeric project override. No cloud resources were created.
The optional direct VM inspection is still locally tested.

The local tests use the observed API shapes and cover mismatched regions,
foreign subnets, incomplete platform inventory, changed GPU counts,
and public worker addresses.
[Platform fields](https://github.com/nebius/api/blob/main/nebius/compute/v1/platform.proto)
· [Instance lookup](https://docs.nebius.com/cli/reference/compute/instance/get)
