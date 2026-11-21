# GPU profile desk review, 2026-11-21

CORE-06a / P22-B2. Offline review of the first AWS GPU profiles. This is the numeric binding the
approved image build and run will use; the AMI ID and launch-template version are deliberately
placeholders until that build.

## Chosen profiles

| | `aws-l4` | `aws-a10g` |
|---|---|---|
| Instance | `g6.xlarge` | `g5.xlarge` |
| vCPU / memory | 4 / 16 GiB | 4 / 16 GiB |
| Accelerator | 1 × NVIDIA L4 (24 GB) | 1 × NVIDIA A10G (24 GB) |
| Region / zone | `us-east-1` / `us-east-1a` | `us-east-1` / `us-east-1a` |
| Network | private subnet, worker SG, no public address | same |
| Declared price | `$0.8058/h` (`805800` micros) | `$1.0060/h` (`1006000` micros) |
| Catalog | `infra/provider-catalog/aws-gpu-l4.json` | `infra/provider-catalog/aws-gpu-a10g.json` |
| Worker image | `infra/worker-ami/gpu/l4.json` | `infra/worker-ami/gpu/a10g.json` |
| Driver / toolkit / Docker | `575.57.08` / `1.18.0` / `28.3.0` | same |

Prices are the declared on-demand figures for the review; the frozen run packet must re-read the
account's price before approval. `g6.xlarge` and `g5.xlarge` are the smallest single-GPU shapes
for these classes; both fit the 24 GB L4/A10G fixture target.

## Required at build/launch

- AMI built from `provision.sh` with `WORKER_GPU=l4|a10g`, the pinned driver/toolkit artifacts and
  their SHA-256, and the matching `gpu-profile.json`.
- A **versioned launch template** per profile: AMI ID, instance type, worker SG, instance profile,
  IMDSv2 hop limit 1, no public IP. The template ID/version replace the placeholders in the
  catalog profile; a numeric version is required, never `$Latest`.
- Create-time tags bound to the run, and a client token derived from the exact request (image,
  instance, zone, template version, allocation) so a retry is idempotent.
- IMDSv2-only, SSM relay only, no SSH key.

## Consistency check (code)

`cmd/sema-app/provider_catalog_gpu_test.go` maps each catalog GPU type to its worker profile
(`L4` → `NVIDIA L4`, `A10G` → `NVIDIA A10G`) and requires the profile's minimum memory to cover
the declared accelerator. A catalog edit that drops the mapping, memory floor or pin fails.

## Open (live)

- Bake the AMI with the pinned artifacts; record its ID and the agent digest.
- Fill `image` and launch-template fields, then re-run the conformance/catalog tests.
- One approved L4 or A10G run closes CORE-02b/c, PROV-05 and P22-B2.
