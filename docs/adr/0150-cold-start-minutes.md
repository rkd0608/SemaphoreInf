# ADR-150: Size the GPU worker disk for cold start and pull the image beside the weights

- **Status:** Accepted 2026-12-17 (cold-start minutes task). Builds on ADR-112 (placement
  copies and image mirror) and ADR-142 (parallel weight download). The worker-image part is a
  plan for the next bake, which ADR-148 (R595 worker image) owns.

## Context

A fresh Nebius H100 worker for `reality-quest-vision` (revision `rev_4c3af4ef`, prod release
`664e1f214108`, so ADR-142's parallel download was live) took 19m22s from recorded intent to
ready on 2026-12-17:

| Phase | Took | Notes |
|---|---|---|
| intent → agent joined | 1m42s | ~62s Nebius provisioning before the kernel starts, ~40s boot, enroll |
| weights (grants → verified) | 4m47s | 17.5 GB, 61 MB/s |
| image pull | 9m44s | 11.19 GB compressed, 42 layers, largest 5.13 GB |
| artifact verification | 14s | re-hash before the container starts |
| container creation | 71s | |
| application startup | 1m43s | vLLM load and warm-up |

The weights and the image are fetched from the same region (the placement copy and the Nebius
registry mirror of ADR-112), with 16 streams for the weights. Both still ran at about 60 MB/s,
and so did nothing that touched the network differently. The common factor is the boot disk.

Nebius Network SSD gives 15 MiB/s of read and of write bandwidth per 32 GiB unit. The prod
worker profile had a 120 GiB `NETWORK_SSD` boot disk: 4 units, 60 MiB/s, which is the 61 MB/s
the weights measured. Docker 28's graph driver writes each compressed blob to a temporary
file and then extracts it, so an 11.19 GB image that unpacks to about 25 GB writes about
36 GB: 9.5 minutes at 60 MiB/s, which is the 9m44s measured. The 71s container creation is
consistent with the kernel flushing the pull's dirty pages to the same slow disk.

The two downloads also ran one after the other: the agent pulled the image only once the
weights had verified and a replica slot was claimed, although the image was known from the
moment the worker enrolled.

## Decision

1. **Boot disk sized for throughput, not capacity.** The Nebius worker profile gains
   `disk_type` (`network_ssd`, `network_ssd_non_replicated`, `network_ssd_io_m3`); NVMe types
   must be a multiple of 93 GiB and are created with managed encryption
   (`pkg/provider/nebiusprov/boot_disk.go`). Prod uses **465 GiB
   `network_ssd_non_replicated`**: 5 units of 82 MiB/s write and 110 MiB/s read, so about
   410 MiB/s write and 550 MiB/s read, seven times the old disk.
   - Non-replicated suits a worker: it holds nothing that is not re-fetched and re-verified on
     the next start, and a lost disk is a lost worker, which the fleet already replaces.
   - Quota (eu-north1): `compute.disk.size.network-ssd-non-replicated` is 4 TiB, so eight
     workers fit (8 × 465 = 3720 GiB) within the 8-instance quota. A larger disk per worker
     needs a quota raise first.
   - Cost: $0.053 per GiB-month, about $0.034 an hour per worker, under 1% of an H100.
   - `semafore_deploy.py release` writes the disk into the fleet catalog's Nebius profile
     (`providers.json` and `nebius-profile.json`), as it does the agent. The profile id does not
     include the disk, so running workers are untouched; new workers get the new disk.
   - Older binaries decode the catalog strictly and refuse `disk_type`. The release record
     lists the optional catalog fields its binary reads (`catalog_features`), and a rollback to
     a release that does not list `disk_type` takes the field out (the size stays, at Network
     SSD speed). Hosts read the catalog only when their bootstrap runs, so a host the roll has
     not reached yet keeps the copy it booted with.
2. **The image pull starts with the weight download.** `POST /artifacts` also returns the
   revision's verified image with the placement mirror as its pull reference: exactly what a
   replica claim on that allocation would carry (`deliveredImage`, using the claim's
   `placementImage`). The prepared worker starts an `agent.ImagePrefetch` as soon as it reads
   it. The agent's pull step joins that pull instead of starting its own, and falls back to its
   own pull when the prefetch failed, ran for another reference, or the image is gone. A
   start whose deadline ends while it waits abandons the prefetch (cancels the pull), so the
   next start pulls on its own instead of rejoining a stalled pull.
   - Trust is unchanged. The prefetch is the same digest-pinned mirror pull with the same VM
     credential, started only when the mirror matches the verified manifest
     (`ResolvedImage.ValidateFor`). A replica slot is still claimed only after the weights
     verify, the container is still created from the verified image only, and the image digest
     is still checked at creation.
   - The worker reports `started`, `pulled` or `failed` to `POST
     /v1/worker-enrollment/{id}/image_pull` (forwarded by the edge, like the other worker
     routes). Only the allocation's live worker credential may report, and each milestone is
     recorded once on the allocation timeline. The edge rule is Terraform
     (`infra/terraform/staging/edge.tf`), which `release` does not apply: run
     `semafore_deploy.py infra --env <env>` for it. Until then the edge refuses the report,
     which the worker logs; the overlap itself does not depend on it.
3. **Every start shows its phases.** `app status` carries, per allocation, a `start` timeline:
   machine boot, weights (with bytes, so MB/s), the image pull beside them, then the first
   replica's own steps from its timeline. The CLI prints the latest worker's start as a table
   under the workers, with the time each phase began and how long it took. In the replica's
   steps, `image_pull_wait` is how long it still waited for the prefetched pull. Timelines are
   read for at most ten allocations, in a savepoint: a failure leaves them out and is logged,
   and never fails `app status`.

## Image delivery: what is durable

The registry is not the bottleneck: the Nebius mirror already sits in the workers' region.
What remains, in order of payoff:

1. **Disk throughput** (this ADR). It bounded both downloads and container creation.
2. **Overlap** (this ADR). The longer of weights and image is paid, not their sum.
3. **Worker image with the engine base layers already present.** A catalog engine image
   (vLLM cu129 today) is most of an app image's bytes; with its layers in the boot image an
   app pull fetches only the app's own layers. The bake tooling already pulls digest-pinned
   images into the boot disk (`prepull_images` in `nebius_gpu_bake.py`, `R7_PREPULL_IMAGES`
   in `provision-r7-gpu.sh`). The next bake (ADR-148, R595) should
   - pre-pull the catalog's default engine images by digest (`images.json` on that branch),
   - install `pigz` from the pinned manifest so Docker decompresses with `unpigz`,
   - set `max-concurrent-downloads` to 6 in `daemon.json`.
   That needs a paid bake (~$10) and its own approval. A larger boot image also costs a little
   provisioning time, to be measured on that bake.

Rejected: Docker's temporary directory on tmpfs (an 11 GB image on an H100 host's RAM, and a
failed pull would leave it there); a second registry mirror (the existing one is in region);
lazy-pulling snapshotters (stargz, SOCI) for now (a containerd snapshotter change across the
fleet, and vLLM reads most of its image at start anyway).

## Consequences

- Expected on the same app: boot unchanged (1m42s); weights about 1 minute; the image pull,
  now beside the weights and bounded by decompression rather than the disk, 2 to 4 minutes;
  container creation seconds; application startup unchanged (1m43s). That is about 6 to 8
  minutes to ready instead of 19. The first measured H100 start after release records the real
  figures in the continuation state.
- Reaching 3 to 4 minutes needs item 3 above (image pull under 30 seconds) and then leaves
  boot and the app's own startup as the remaining minutes.
- A Nebius worker now uses NVMe quota instead of Network SSD quota.
- Older workers keep working: they ignore the new delivery field and never report a pull, and
  the API accepts their starts as before. A worker on the new agent against an older API gets
  no image in the delivery and pulls as before.
