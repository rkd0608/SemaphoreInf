# 10: Our provider adapters and cold start (read-only map, 2026-12-18)

Mapped from `pkg/provider/*`, `infra/provider-catalog`, `infra/worker-ami`, `infra/worker-image-nebius`, ADR-088/104/112/131/137/138/143/148/150 and `docs/verification`. Spot-checked: `pkg/agent/gpu.go:44` (GPU query fields), no `StopInstances`/`StartInstances` in `pkg/provider`, `infra/worker-image-nebius/images.json`.

| Provider | GPU unit | Boot image | Driver control | Disk | Artifact copy / mirror (ADR-112) | Host reuse | Qualified? |
|---|---|---|---|---|---|---|---|
| AWS EC2 | 1-GPU VM (`g5.xlarge` A10G, `g6.xlarge` L4); H100 needs P5 quota (case opened, not granted) | our baked AMI required for GPU; GPU AMI never built (placeholder ID) | ours (575.57.08 in `infra/worker-ami/gpu/*.json`) | AMI default root volume; no block-device mapping set (`ec2prov/launcher.go:310-346`); no local NVMe used | none: platform S3 (gateway endpoint) + ECR, the source of all mirrors | none; shutdown behaviour = terminate | CPU workers live; GPU code + offline tests only |
| Nebius | 1-GPU VM (`gpu-h100-sxm` `1gpu-16vcpu-200gb`); 8-GPU preset supported, not qualified | **baked** `computeimage-e00q00k3ynmtj8rs8k` (`h100-r575`); `h100-r595` pending bake | ours (driverless base + pinned `.run`) | 465 GiB `network_ssd_non_replicated` ≈ 410/550 MiB/s (ADR-150); no local NVMe | **yes**: Nebius S3 + `cr.eu-north1.nebius.cloud`, per (revision, placement) | retained-host pool code, operator-registered; not live | **yes**: H100 M0 passed 2026-12-14; account suspended and stack teardown requested 2026-12-18 |
| Crusoe | **8×H100 host** (`h100-80gb-sxm-ib.8x`) | custom image by immutable ID required; refused without image proof | would be ours (not built) | boot disk only; extra disks refused | none | `HostAdapter` (create/observe/terminate) built, not wired into `cmd` | read-only API discovery; GPU and image quota 0 |
| Scaleway | 1-GPU VM (`H100-1-80G`); multi-GPU refused | private baked image required; none built | would be ours | `l_ssd` local SSD 64–1024 GiB | none configured (generic S3 hook exists) | none | recorded-fake tests only |
| DigitalOcean | 1-GPU Droplet (`gpu-h100x1-80gb`); multi-GPU refused | private baked image required; none built | would be ours | fixed by Droplet size (root + scratch, ephemeral) | none configured | none | recorded-fake tests only |

## Facts that matter for cold start across clouds

1. **One baked image per provider × GPU × driver.** Every GPU adapter boots our prepared image: Docker, the pinned NVIDIA driver, the toolkit and the helper image. Workers never use a provider's stock image. So the driver is ours on every cloud, which keeps startup-cache and snapshot keys stable. Only Nebius H100 R575 exists today.
2. **One in-region copy store and registry per placement.** This is built and live only for Nebius. Cross-cloud egress is paid once per (revision, placement) at prepare time; workers then read in-region. AWS reads the platform S3/ECR directly. Scaleway and DigitalOcean have none.
3. **Disk is per provider.** Only Nebius is tuned. EC2 uses the AMI default root (would be gp3 baseline 125 MB/s unless set). Scaleway local SSD and DigitalOcean scratch are ephemeral but local.
4. **No stop/start (parking) and no live host reuse on any provider.** Crusoe's 8-GPU unit makes host sharing (ADR-131/138) mandatory there.
5. **Worker GPU report lacks SM count and compute capability.** It reports name, UUID, memory, utilisation, temperature, power, driver and CUDA max (`pkg/agent/gpu.go:29-44`). The startup-cache key needs `compute_cap` and SM count; `nvidia-smi --query-gpu=compute_cap` gives the first, and NVML/`deviceQuery` the second. This is a small agent change.
6. **Placement CUDA is declared per placement, not observed per worker** (ADR-148). Host pools are not yet routed by CUDA.
