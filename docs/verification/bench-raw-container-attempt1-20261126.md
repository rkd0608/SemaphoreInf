# Q-014 raw-container attempts 1-2: L40S capacity refusals — cloud failure

- Dates: 2026-11-26 (attempts 1 and 2)
- Environment: **real cloud GPU** (Nebius eu-north1, operator-authorized runs launched by
  the writer session at the user's explicit instruction)
- Plan: attempt 1 `dist/bench-raw-container-20261126/raw-plan.json`,
  SHA-256 `394276d707227cb12922ccd9aaf71fb35d8ac2e70964453a1ac0fa03f5693eba`;
  attempt 2 `dist/bench-raw-container-20261126/raw-plan-b.json`,
  SHA-256 `5c104b5e4e8ce42b2055905e1ac2436e957d47e394a624a4e9212c7cfe0c8d90`
- Results: `dist/bench-raw-container-20261126/run/result.json` and `.../run-b/result.json`
  — status **fail**, cleanup **verified_empty: true** for both (all-page listings empty,
  no errors; independent read-back: 0 instances, 0 disks, 0 benchraw security groups)
- Failure class: **cloud** (provider capacity refusal; not product, harness or packet)

## What happened

Both attempts: freeze + authorize + claim passed; the security group (operator-/32 SSH +
echo 8765 + egress) and boot disk created cleanly; the L40S create was accepted and
scheduled, then failed with **`NotEnoughResources`** — *"VM schedule timeout, most likely
due to insufficient hardware resources"* — requested `1gpu-8vcpu-32gb`,
**`retry_type: NOTHING`** (provider's own operation records, read back live):

| Attempt | Operation | Scheduling window | Result |
|---|---|---|---|
| 1 | `computeoperation-e00ts4eydqsecq9tdc` | 12:51:47 → 12:57:08 (5m21s) | NotEnoughResources |
| 2 | `computeoperation-e00ygjmjw25b88ezx9` | 18:25:20 → 18:30:40 (5m20s) | NotEnoughResources |

Each runner teardown deleted the partially-created instance (confirmed NotFound after),
disk, rules and group, verified by independent re-listing.

## Verifications done online before the run (user-authorized)

- **Source image**: `computeimage-e00xp676xfsp3nnn62` is `ubuntu24.04-driverless.0.2.1108`
  (Ubuntu 24.04, kernel 6.11, AMD64, READY, min disk 10 GiB < 60 GiB) — the exact base
  image the successful R8 L40S bake used (`dist/r8-observation-20261125/gpu-image-plan.json`).
- **GPU count flag**: none exists; the GPU count is implicit in the preset. The runner's
  nonexistent `--resources-gpu-count` flag was removed before the freeze; the audit's
  create spec shows the corrected shape (`resources: {platform, preset}` only).
- **Runner↔plan integrity**: the frozen plan pins the runner at
  `05b8f582d214df0b…`, byte-identical to the file that executed.

## Live capacity (resource-advice, read back after attempt 2, effective 18:18Z)

- **Every L40S variant in eu-north1 — platform `gpu-l40s-a` and `gpu-l40s-d`, all
  presets — is 0 of 8 on-demand available** (AVAILABILITY_LEVEL_LOW), preemptible 1/8.
- For contrast, `gpu-h100-sxm / 1gpu-16vcpu-200gb`: on-demand **8 of 8** and preemptible
  **8 of 8**, both HIGH, in all four fabrics. H200 1gpu: 3/8 LOW.
- The attempt-2 launch was gated on a fresh advice read showing on-demand 1/8 at 18:05Z;
  the scheduler still could not place the VM 20 minutes later. **The advice's
  `available` is advisory and does not guarantee placement.**

## Consequences

- Both single-attempt claims are **consumed**; no automatic retry (by design).
- A retry needs a fresh freeze + fresh explicit approval (per-run approval is the only
  cost gate; the envelope is non-gating).
- Q-012's platform run needs an L40S worker too, so L40S availability gates all of
  Phase 1 — the same wall the platform run would hit.
