# R7 L40S image bake plan (draft for approval), 2026-11-22

**2026-11-23 UTC update:** bake B failed on upload and verified temporary cleanup.
Corrected immutable packet D downloads the same verified vendor bytes on the builder;
one operator command performs the corrected bake and then R7 after real preflight.
No D authorization/claim exists until explicit operator execution. See
[current evidence and commands](../verification/r7-preparation-and-bake-20261123.md),
which supersede older open-pin/readiness statements below.

This is the **pre-approval draft** of the bounded Nebius L40S worker-image bake — the R7
readiness report's step 4 ("pin L40S runtime profile and exact CUDA base; perform a
separately approved bounded L40S image bake from that pack. Require real-device preflight
and verified builder cleanup"). Nothing here authorizes spend: the frozen plan JSON is
generated from this draft only after explicit user approval, and the bake runs only then.

## What is already pinned

- The **runtime profile** is frozen: [`infra/worker-ami/gpu/l40s.json`](../../infra/worker-ami/gpu/l40s.json)
  — platform type `L40S`, Docker 28.3.0, driver 575.57.08, toolkit 1.18.0, 48 GB memory
  floor, matching the digested [`artifacts.json`](../../infra/worker-ami/gpu/artifacts.json)
  pins the B2 AMI recipe already uses.
- The **worker agent is not yet pinned for R7**. The retained r6e `sema-linux`
  (`88115d03…aabb68c6c6`) is the R6 artifact, not an accepted R7 agent pin. The hosted
  GPU implementation changed `cmd/sema-app/prepared_worker.go` and runtime preflight
  (`6f7f2b3`); build and freeze a new agent/fixture pack after those changes and the
  remaining R7 work settle, then record its full SHA-256 before baking.
- The **real-device preflight** is the shipped command: `sema-app worker-preflight
  --gpu-profile l40s.json` — pinned Docker/driver/toolkit versions, exactly one host
  device, and the same device through CDI inside a container.

## Open pins the approval must resolve

0. **The final R7 agent/fixture pack**, including the newly built agent's full SHA-256
   and source provenance. Do not use the older R6 binary merely because it is pinned.
1. **The CUDA base image** in eu-north1 (a stock Ubuntu image ID from Nebius's catalog).
   Not chosen yet; the frozen plan carries the exact ID and its minimum disk.
2. **The cost envelope.** One `gpu-l40s-a` builder (offered preset `1gpu-8vcpu-32gb`) for at
   most **2 hours**, plus one run-labelled image retained in storage. The concrete money
   envelope is filled from Nebius's published console price at approval time; no corpus
   price is trusted for this.
3. Disk: **60 GiB** for the driver, Docker, toolkit and one fixture image layer set
   (the pinned driver alone is 390 MB; CDI and CUDA layers dominate).

## Scope and steps (the R6 bake's proven shape, GPU-shaped)

Region `eu-north1`, project `project-e00grpdppr00rfn67esey8`, the packet's network/subnet;
one VM, one labelled managed disk, at most one concurrent build; SSH only from the
operator CIDR through a temporary per-build group; ephemeral SSH key in process memory
only; wall clock bound 2 hours.

1. Verify the base image is READY in the project and its minimum disk fits; verify agent
   provenance by SHA-256.
2. Register the run in `active_resources` and claim a fresh work directory before any create.
3. Create one run-labelled `gpu-l40s-a` builder VM from the exact base image.
4. Install Docker 28.3.0, the digested driver 575.57.08, toolkit 1.18.0 and CDI; upload the
   pinned agent, verify its SHA-256, install it at `/opt/semaphore/sema-app`.
5. **Real-device preflight on the L40S**: `worker-preflight --gpu-profile l40s.json` must
   pass on hardware; any drift (name, memory, versions, CDI) fails the bake.
6. Remove builder access and cloud-init state, stop the VM, snapshot its disk to a
   run-labelled image; require READY.
7. Delete the temporary VM, disk and group/rules; independently verify run-owned listings
   empty (the R6 closeout's verified-empty standard). Retain only the qualified image and
   its receipt; record the image ID and minimum disk for the R7 inputs.

On failure: stop, preserve the first error, reconcile every run-labelled create, delete
temporary resources, retain cleanup records until verified. No blind retries.

## After the bake

The image is a **prerequisite**, not the run: the Nebius-first R7 run (Speaches STT and
the GPU-echo fixtures on the L40S through hosted ingress) is a separate, separately
authorized frozen plan, built after R7 step 2 (the L40S catalog profile, the freeze mode,
the `r7` row with GPU-01..04, and the fixture packs) lands locally.
