# Q-014 raw-container attempt 1: L40S capacity refusal — cloud failure

- Date: 2026-11-26
- Environment: **real cloud GPU** (Nebius eu-north1, operator-authorized run launched by
  the writer session at the user's explicit instruction)
- Plan: `dist/bench-raw-container-20261126/raw-plan.json`,
  SHA-256 `394276d707227cb12922ccd9aaf71fb35d8ac2e70964453a1ac0fa03f5693eba`
- Result: `dist/bench-raw-container-20261126/run/result.json` — status **fail**,
  cleanup **verified_empty: true** (all-page listings empty, no errors)
- Failure class: **cloud** (provider capacity refusal; not product, harness or packet)

## What happened

1. Freeze + authorize + claim all passed (claim `fc5127212a6649d2857403156d112eda`).
2. Security group `vpcsecuritygroup-e00gr240v5yexcvm3m` (operator-/32 SSH + echo 8765 +
   egress) and boot disk `computedisk-e00h28xcttf2yase9j` created cleanly.
3. The L40S create was accepted: `computeoperation-e00ts4eydqsecq9tdc` scheduled the VM
   for **5m21s** (12:51:47 → 12:57:08) and failed:
   **`NotEnoughResources`** — *"VM schedule timeout, most likely due to insufficient
   hardware resources"* — requested `1gpu-8vcpu-32gb`, **`retry_type: NOTHING`**
   (provider's own operation record, read back live).
4. The runner's teardown deleted the partially-created instance
   (`computeinstance-e00hvz0rdwe5510wgk`, confirmed NotFound afterwards), disk, rules and
   group. Verified empty by independent re-listing.

## Verifications done online before the run (user-authorized)

- **Source image**: `computeimage-e00xp676xfsp3nnn62` is `ubuntu24.04-driverless.0.2.1108`
  (Ubuntu 24.04, kernel 6.11, AMD64, READY, min disk 10 GiB < 60 GiB) — the exact base
  image the successful R8 L40S bake used (`dist/r8-observation-20261125/gpu-image-plan.json`).
- **GPU count flag**: none exists; the GPU count is implicit in the preset. The runner's
  nonexistent `--resources-gpu-count` flag was removed before the freeze; the audit's
  create spec shows the corrected shape (`resources: {platform, preset}` only).
- **Runner↔plan integrity**: the frozen plan pins the runner at
  `05b8f582d214df0b…`, byte-identical to the file that executed.

## Live capacity at failure time (resource-advice, effective 12:47Z)

- `gpu-l40s-a / 1gpu-8vcpu-32gb` eu-north1: on-demand **0 of 8 available**
  (AVAILABILITY_LEVEL_LOW, `available` field absent); preemptible 1 of 2.
- For contrast, `gpu-h100-sxm / 1gpu-16vcpu-200gb`: on-demand **8 of 8 available**
  (HIGH) in at least one fabric.

## Consequences

- The single-attempt claim is **consumed**; no automatic retry (by design).
- A retry needs a fresh freeze + fresh explicit approval (per-run approval is the only
  cost gate; the envelope is non-gating).
- Q-012's platform run needs an L40S worker too, so L40S capacity gates all of Phase 1.
