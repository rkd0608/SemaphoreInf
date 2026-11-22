# Local hosted-GPU worker path (R7 step 1), 2026-11-22

Local build only, per the [R7 readiness report](r7-readiness-20261122.md)'s own order: the
qualified single-GPU hosted path with regression tests, simulated GPU evidence labelled as
such. No Nebius or AWS instance, image bake, quota change or paid run; the real-device
preflight happens only at the separately approved L40S bake.

## What opened, and why it is a qualified path, not a removed guard

The readiness report named five CPU-only refusals. Each became a check with teeth:

1. **Placement** (`pkg/provider/{ec2prov,nebiusprov}/launcher.go`): the blanket "prepared
   worker currently serves CPU revisions only" refusal is gone. What remains is the exact
   accelerator match that was already there: `spec.AllowsGPU(profile.GPU)` refuses a GPU
   revision on every CPU profile and enforces type and count on GPU profiles — a GPU revision
   is admitted only on the profile that provides exactly its GPU (test: matching type/count
   admitted; count mismatch and CPU profile refused).
2. **Slot admission** (`worker_readiness.go ClaimSlot`): the CPU-only guard became
   `spec.AllowsGPU(claim.Slot)`: the worker's claimed slot must match the revision exactly.
   A CPU slot still serves only CPU revisions; a GPU slot serves only its own GPU type and
   count (Pg test drives the full flow — allocate, challenge, redeem, join, artifact
   verification, claim — with count, type and CPU-slot mismatches refused).
3. **Agent execution** (`cmd/sema-app/prepared_worker.go`): `--gpu-profile <json>` runs the
   real preflight before enrollment — a worker that cannot serve its pinned profile never
   takes the allocation — and the slot plan is built only from the preflight's attested
   inventory: the platform type from the pinned profile, the one exact CDI-verified device.
   `gpuSlotLayout` covers the CPU default (unchanged) and the attested-GPU case.
4. **Runtime preflight** (`worker_preflight.go`): the profile gains `gpu_type` (the catalog
   name a revision's placement matches), and `verifyWorkerRuntime` now returns the attested
   device it verified — pinned Docker, driver and toolkit versions, exactly one host device,
   and the same device through CDI inside a container. The fake-command test still covers
   the drift cases (toolkit drift, a different in-container GPU, remap and init failures).
5. **Weights and secrets** (`pkg/agent/app_replica.go`): artifacts and runtime secrets open
   for GPU revisions on the exact image path — every other condition stands (resolved
   digest, organization, operator store), and the exact device binding
   (`--gpus "device=<uuid>"`, `len(GPUs) != spec.GPU.Count`) is unchanged and still enforced.

The exact per-device binding, sampling, idle baseline and recycle supervisor already existed
(P22-A4) and now simply receive a real layout on the hosted path.

## The L40S freeze candidate

`infra/worker-ami/gpu/l40s.json` pins the platform type, Docker 28.3.0, driver 575.57.08 and
toolkit 1.18.0 — the same digests-pinned artifacts as the B2 AMI recipe (`artifacts.json`),
with the L40S's 48 GB memory floor at 46000 MiB. The approved bake's real-device preflight
verifies the exact name and memory against hardware; a mismatch fails the bake, per the
profile's design. The pinned-profile test covers L4, A10G and L40S.

## Evidence

`pkg/directory/appdir`, `pkg/agent`, `pkg/provider/{ec2prov,nebiusprov}` and `cmd/sema-app`
all pass `go test -race -count=1` against loopback PostgreSQL 17 (jobs `r7-gpu-claim-8`,
`r7-gpu-regression-9`, cleanup confirmed: 69.3 s, 8.6 s, 3.1 s, 2.3 s, 12.9 s).
golangci-lint `--new-from-rev=HEAD` reports 0 issues on the changed packages.

## Limits

- Every GPU observation here is simulated: fake provider profiles, fake `nvidia-smi` /
  `nvidia-ctk` / `docker` command shims, a stubbed inventory. No real device evidence is
  claimed; that is exactly what the approved bake and its real-device preflight are for.
- The staging catalog still has no L40S profile (`staging_nebius.nebius_worker_profile`
  hardcodes GPU count 0), the capacity/freeze mode accepts only p5.4xlarge, there is no `r7`
  row with GPU-01..04 judgments, and the Speaches and GPU-echo fixture packs are not built —
  that is the readiness report's step 2 (the next bounded piece).
- The hosted run itself (Nebius-first R7) remains behind a fresh plan, estimate, approval
  and process-only credentials, as does the image bake.
