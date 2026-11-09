# S4.5 GPU fleet run, attempt 1: FAIL at the warm floor (2026-11-08)

- **Plan:** [s45-fleet-plan-20261108.json](s45-fleet-plan-20261108.json), `2555f85d…`.
- **Authorization:** `campaign_s45_gpu_fleet_authorization` (user: "Approve both"), now
  **consumed**.
- **Report:** [s45-fleet-20261108.json](s45-fleet-20261108.json). Run `b2f4be90…`, cluster
  `s45-b2f4be90`.
- It ran only after the [Modal CPU rehearsal passed](s45-rehearsal-20261108.json).

## What happened

1. The launcher built the Moshi image from Kyutai's pinned context (digest verified) and booted
   the control-plane sandbox. It deployed Moshi through the API and started the controller.
2. The controller allocated **one H100 sandbox** (`sb-44OFTlT5a3TJkpg04QVYNp`) through the Modal
   provider, tagged atomically. The rehearsal had already proven this path.
3. **The replica never became ready within 1800 s.** The sandbox's output shows Kyutai's
   unmodified entrypoint (`uv run …`) was still **downloading Python 3.10 and about 4 GB of
   dependencies** when the limit expired: torch 858 MB, cuDNN 674 MB, cuBLAS, NCCL, cuSPARSE and
   others. It had not reached the roughly 15 GB weight download. Nothing failed outright: the
   container is built to resolve everything at start-up, and fetching it from scratch took
   longer than 30 minutes.
4. The launcher stopped at phase 1 by design, and phases 2–6 did not run. Its cleanup
   terminated the control plane.

## Cleanup

- **Launcher bug:** the sweep sent `terminate()` to the GPU sandbox but re-checked only 5 s
  later, while it was still stopping, so the report says `cleanup_confirmed: false`.
- **Owner action:** the owner terminated that exact, registered sandbox with `wait=True` (exit
  137). The app then had **0 running sandboxes**, and the resource registry is resolved.
- **Fix needed:** the launcher must use `terminate(wait=True)` and re-list before declaring
  cleanup.
- **Spend:** about 31 min of one H100 plus about 32 min of the CPU control plane. That is within
  the $18.50 reservation; cumulative reservations are $232.809999, not billing.

## What this proves, and what it does not

- **Proven on real GPU hardware:** the provider allocates and tags an H100 sandbox on demand
  from the controller, and the sandbox starts the customer's container unchanged.
- **Not proven:** the fleet phases. Scale-up, max replicas, scale-down, the sustained session
  and delete are unproven on GPU, and the Opus fixture is untested against Moshi.

## Finding

**A container that installs gigabytes of dependencies and weights at start-up cannot scale on
demand.** Every new replica pays the full cost: more than 30 minutes here. Real customers bring
images like this. The platform needs a **persistent cache for the model's downloads**, reused
across replicas: the standard approach on Modal-like platforms, and likely why S3's single
Moshi run worked. With it, only the first warm-up pays the download, ideally on CPU before any
GPU is allocated.

## Proposed single correction (not applied; needs user approval)

- A shared cache volume per app, mounted at the model's cache paths (uv and Hugging Face). This
  adds no change to the model's image or code.
- A **CPU prewarm step** that runs the container's own start-up once on CPU, up to the point
  where the model needs a GPU, so dependencies and weights land in the volume before any H100
  is allocated.
- The launcher sweep switched to `terminate(wait=True)` with a re-list.

This would be **attempt 2 of the 2 allowed for S4.5**, with a fresh single-use authorization
and a re-generated plan. If it fails, S4.5 stops for a user scope review.
