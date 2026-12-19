# ADR-148 — An R595 GPU worker image, CUDA facts from the pinned driver, and CUDA routing

Status: proposed, 2026-12-17. Built and tested locally (Go with Postgres 16, Python
validation). **Nothing paid has run.** The R595 image is not built: `images.json` lists it as
`pending_bake`, and no placement uses it. The rollout below needs the user's fresh approval at
each paid step.

**Amendment proposal not adopted; driver pin unchanged (user, 2026-12-18: "Keep .13").** The
image keeps **595.112.13**. On 2026-12-18 C1 proposed moving to 595.112.07, the only R595 build gVisor's
nvproxy registers, because customer GPU containers and their snapshots now run under gVisor (ADR-153
Amended). The user first agreed ("Use 595.112.07"), then reversed it after the security check:
- **Why 595.112.07 was rejected:** NVIDIA security bulletin 5950 ("GPU Display Driver Update -
  December 2026", published 2026-12-07, updated 2026-12-09,
  github.com/NVIDIA/product-security/blob/main/2026/5950/5950.md) lists **CVE-2026-65152**, CVSS
  8.8 (a local, unprivileged attacker with GPU device access modifies read-only memory through
  the kernel driver). Its Linux R595 rows name every version before 595.112.13 as affected, and
  595.112.13 as the fix. That attacker is exactly a tenant's container, so the fleet keeps the fix.
- **How gVisor runs on 595.112.13:** runsc starts with `--nvproxy-driver-version=595.112.07`. The
  open-gpu-kernel-modules diff 595.112.07...595.112.13 is one commit, and none of its 17 files is
  an SDK parameter header (`src/common/sdk/nvidia/inc`) or a UVM ioctl header: it adds permission
  checks, the CVE fix. That is the evidence gVisor uses to register a build on an older ABI.
  `snapshot.NvproxyPolicy` makes the flag the default on 595.112.13, runs 595.112.07 natively, and
  refuses any other host driver without an explicit operator override.
- gVisor documents the forced ABI as not officially supported. The paid gVisor evaluation must
  pass the ADR-127 protocol with it on 595.112.13 (desk study §8a). The upstream registration of
  595.112.13 on the 595.112.07 ABI is drafted for the user to submit:
  [`coldstart-c1-gvisor-nvproxy-595-112-13-registration.md`](../verification/coldstart-c1-gvisor-nvproxy-595-112-13-registration.md).
- The NVIDIA ubuntu2404 repository has `nvidia-fabricmanager`, `libnvidia-nscq` and `nvidia-imex`
  at 595.112.13-1ubuntu1 (checked 2026-12-18), so nothing in this ADR's bake changes.
- Every future driver change must pick a version the pinned gVisor release lists, or extend the
  policy with the same header evidence. A driver change invalidates every snapshot (ADR-153).

## Context

Nebius GPU workers boot an image baked from `infra/worker-ami/gpu/h100.json`. It pins NVIDIA
driver 575.57.08, which supports CUDA 12.9 at most. vLLM v0.35.0 is built for CUDA 13.2
(`CUDA_VERSION=13.2.1`), so it cannot start there (2026-12-16, ADR-145). ADR-143 described
moving the fleet to a CUDA 13 driver but left it undone. ADR-145 refuses the mismatch at deploy,
but stays off until the catalog declares each placement's driver.

Driver facts (NVIDIA CUDA 13.2 and 13.2 Update 1 release notes, read 2026-12-17): CUDA 13.0 needs
R580, 13.1 needs R590, and 13.2 needs R595 (595.45.04 or newer). A 13.x app runs on R580 or newer
through minor-version compatibility. Newer drivers run older CUDA apps, so one R595 image serves
both CUDA 12 and CUDA 13 apps.

## Decision

1. **Driver.** The new image pins **595.112.13** (R595, CUDA 13.2), installed with
   `--kernel-module-type=open`. The H100 needs the open modules on R560 and newer, and the
   provision script refuses a proprietary module. R580 (580.196.11, CUDA 13.0) is the recorded
   fallback if R595 fails its bake. Multi-GPU profiles also get the matching
   `nvidia-fabricmanager` and `libnvidia-nscq` (`595.112.13-1ubuntu1`), so NVSwitch systems can
   form their fabric. NCCL comes with the app image, not the worker image.
   - Every artifact is pinned by size and SHA-256 in
     `infra/worker-image-nebius/artifacts-r595.json`.
   - The driver's pin is NVIDIA's published `.sha256sum`.
   - The fabric-manager and NSCQ pins are read from the CUDA repository's `Packages` index over
     HTTPS. That index's `InRelease` signature is not yet verified, and `pin_basis` says so.
2. **Variants, selectable per placement.** `infra/worker-image-nebius/images.json` lists each
   image variant with its profile, its profile digest, its CUDA maximum and its artifact
   manifest:
   - `h100-r575` is the image serving today (`computeimage-e00q00k3ynmtj8rs8k`);
   - `h100-r595` is `pending_bake`, with an empty `image_id`.

   A placement selects a variant by name. Switching back to `h100-r575` is the rollback.
3. **CUDA facts come from the pinned driver, not from a person.**
   - `infra/worker-ami/gpu/driver-cuda.json` maps driver branches to the CUDA they support.
   - A Go test keeps it identical to `appspec.DriverCUDA`.
   - The staging generator (`staging_nebius.fleet_catalog`) and the deploy tool
     (`semafore_deploy.pin_fleet`) derive each GPU profile's `cuda.driver_max` from the profile
     the placement's image was baked from. They refuse a declared fact that disagrees with it.
4. **The build fails on disagreement.** `nebius_gpu_bake.py` validates a plan against its
   `images.json` variant before anything is created. It requires all of these to match:
   - the profile path and digest;
   - the artifact manifest (a byte copy of the pinned source);
   - the driver file and the profile's driver version;
   - the CUDA maximum and the table;
   - fabric manager and NSCQ on multi-GPU profiles.

   On the VM, the provision script and the bake also check that `nvidia-smi` reports the CUDA
   version the table gives for the installed driver.
5. **Routing by CUDA.**
   - A revision records the CUDA its image needs (`app_org_revisions.image_cuda`, migration
     0106; empty when unknown or forward-compatible), including while no placement declares a
     fact.
   - The allocator refuses to put a revision on a placement whose declared driver cannot run
     it. That placement reports it as unavailable for that revision, and the next placement is
     tried.
   - So during a rollout a CUDA 13 revision lands only on R595 workers, and CUDA 12 revisions
     keep running anywhere.
6. **Switching a placement's image** is one dry-run-by-default command that moves the image ID,
   the profile digest and the CUDA fact together:
   `semafore_deploy.py fleet-image --env ENV --placement NAME --image VARIANT [--apply]`.
   - It refuses unless the live release understands the `cuda` field.
   - It refuses a variant that is not baked, or that is for another GPU type.
   - It refuses while a forward-compatibility override is declared.

   With `--apply` it rolls only the API and controller, with the live agent, and records the
   variant in the release record.

## Safety

- **Running workers are not stranded.** Nebius worker identity (`nebiusprov/identity.go`)
  covers platform, preset, subnet, security groups and service account, not the boot image.
  Switching a placement's image changes only what *new* workers boot. Existing workers keep
  their leases, sessions and drain path.
- **A mixed fleet is safe.** Old and new workers can serve the same placement during
  replacement:
  - an old CUDA 12 revision runs on both;
  - a CUDA 13 revision is refused by every placement whose declared driver is older.

  The declared fact is per placement, not per worker, so a placement holding both kinds of
  workers declares the *older* driver until its last old worker is gone. The switch command
  writes the new fact at the same time as the new image ID. To avoid stranding a CUDA 13
  revision on an old worker, switch the image, drain and replace the placement's old workers,
  then admit CUDA 13 apps.
- **Release rollback.** Binaries older than this change reject the catalog's `cuda` field.
  - A release record lists the catalog features it understands (`catalog_features`).
  - Rolling back to a release without `cuda` moves the facts aside to `state/cuda-facts.json`
    instead of deleting them.
  - Rolling forward restores them.
  - The tool never invents a fact.
- **Image rollback.** `fleet-image --image h100-r575 --apply` restores the old image ID, digest
  and CUDA 12.9 fact atomically. A CUDA 13 revision then becomes unplaceable, not crash-looping:
  - the allocator refuses it;
  - ADR-145 refuses new deploys of it.

## Rollout plan (each paid step needs the user's fresh approval)

Order: stage, then the release canary on stage, then prod one placement at a time. Prices are
upper bounds: Nebius H100 at the canary's conservative $4.50 per hour.

| # | Step | Cost |
|---|---|---|
| −1 | **Declare today's facts first,** once a release containing this change is live (`fleet-image` refuses a release that does not list `cuda`). Run `fleet-image --image h100-r575 --apply` on stage, then prod. It writes `cuda.driver_max` 12.9 and turns on the ADR-145 preflight and the routing. Until then, a prod catalog without `cuda` leaves both off, and `vllm@0.35-cu13` would deploy and crash-loop there. | API and controller roll only |
| 0 | Fetch and verify the R595 artifacts (about 430 MB download, about 0.5 GB on disk) | free |
| 1 | Bake `h100-r595`: one H100 for at most 2 h (the bake usually takes under 1 h) | at most $9; envelope $10 |
| 2 | Record the image ID in `images.json` (status `baked`); commit | free |
| 3 | Stage: `fleet-image --env stage --placement nebius-h100 --image h100-r595 --apply` | API and controller roll only |
| 4 | Stage canary on GPU (`gpu-8b`, engine `vllm@0.10-cu128`). Then set `gpu-8b`'s `engine` to `vllm@0.35-cu13` in `infra/canary/canary.json` and run it once more | at most $8 per run (`max_run_usd`) |
| 5 | Prod: the same switch for `nebius-h100`, then replace old workers, then the canary | at most $8 per canary run |

Exact commands (none has been run):

```bash
# 0. Free: fetch and verify (reuses the unchanged toolkit and docker tarballs)
python3 infra/worker-image-nebius/fetch_artifacts.py \
  --source infra/worker-image-nebius/artifacts-r595.json \
  --out dist/r7-image-artifacts-r595 --reuse dist/r7-image-artifacts-a

# 1. Paid: freeze a bake plan like dist/m0-h100-assets-20261213-bake-b.json, with
#    "profile": "infra/worker-ami/gpu/h100-r595.json",
#    "artifact_manifest": "dist/r7-image-artifacts-r595/manifest.json",
#    "worker_image": "h100-r595", "driver_cuda": "infra/worker-ami/gpu/driver-cuda.json",
#    the current release's agent, a new run_id, and every file pinned. Validate (free), then run:
infra/validation/.venv/bin/python infra/validation/nebius_gpu_bake.py --plan dist/r595-bake-plan.json
infra/validation/.venv/bin/python infra/validation/nebius_gpu_bake.py --plan dist/r595-bake-plan.json \
  --run --work dist/r595-bake-run

# 3. Stage switch: dry run, then apply
python3 infra/deploy/semafore_deploy.py fleet-image --env stage --placement nebius-h100 --image h100-r595
python3 infra/deploy/semafore_deploy.py fleet-image --env stage --placement nebius-h100 --image h100-r595 --apply

# 4. Stage canary with GPU (needs the canary enabled for stage). Dry run first: it prints the
#    worst-case cost and touches nothing.
python3 infra/canary/canary.py run --env stage --apps gpu-8b --allow-gpu --candidate-cli ./sema-app --dry-run
python3 infra/canary/canary.py run --env stage --apps gpu-8b --allow-gpu --candidate-cli ./sema-app

# Rollback at any point
python3 infra/deploy/semafore_deploy.py fleet-image --env ENV --placement nebius-h100 --image h100-r575 --apply
```

Check after step 3: the worker page shows `driver_version` 595.112.13 and `cuda_version` 13.2 on
new workers (ADR-143). Prod's other GPU profiles (A10G, L4, L40S on AWS) keep their 575 images and
the 12.9 fact until their own images are rebuilt the same way.

## Not covered

These were found in the independent review (2026-12-17) and are left open:

- **A deploy without an image proof is neither checked nor routed.** The proof is optional for
  specs without artifacts, so a GPU app that names a raw CUDA 13 digest and downloads its weights
  at start can still crash-loop on R575. Follow-up: require a proof for GPU revisions, or have the
  API fetch the image config itself.
- **Revisions created before migration 0106 record no CUDA.** An identical redeploy reuses such a
  revision, so it stays unrouted. Follow-up: backfill `image_cuda` from stored proofs.
- **Host pools are not routed.** Host-pool acquisition does not call `checkRevisionDriver`, and
  `AnyRevision` placements count as able to run anything. Follow-up: route per host from its
  recorded runtime profile.
- **Multi-GPU workers.** `h100-r595.json` is a single-GPU profile. `fleet-image` refuses it for a
  placement with more GPUs per worker, so an 8-GPU H100 set needs its own `gpu_count: 8` variant.
  Only that variant installs fabric manager and NSCQ.
- `provision-r7-gpu.sh` skips its CUDA check when `driver-cuda.json` is absent (legacy plans).
  New plans always upload it, and the bake checks the reported CUDA independently.
- `GET /capabilities` shows the placements' driver facts to every member who can read apps.

- Only the H100 has an R595 profile. The A10G, L4 and L40S worker images on AWS need the same
  rebuild through the AMI path. Until then they declare 12.9.
- The `cuda` fact is declared per placement from the baked profile, not reported by each
  worker at enrolment.
- Hosted remote builds (`BuildPublication`) carry no image config, so their revisions record no
  CUDA need and are not routed. Managed deployments are CPU-only today.
- The `InRelease` signature of NVIDIA's apt repository is not verified. The `.deb` pins come
  from its HTTPS `Packages` index.
