# Plan-23 Phase 2b: plan 24/25 code on L40S, serving-check A/B (directory vs local) — 2026-11-28

Real cloud, operator-approved 2026-11-28 ("Yes, start the bake"; two stacks in sequence, one per
serving-check mode). Platform code: HEAD 85dbab4 plus the uncommitted Phase 2b prep diff
(serving_check plumbing, configurable RDS class, opt-in gateway Server-Timing, bench launcher
`--freeze-config`/`--load-client`); reviewed (no defects, three hardening notes applied).
Delta list: `dist/bench-20261128-p2b/delta-vs-run-bench-1.md`.

| Piece | Identity |
| --- | --- |
| L40S bake | plan `1ad7820f…` (retry b; attempt a `3d5e5bbe…` failed at image create on `compute.image.count` limit 5, cleanup verified empty; `computeimage-e00a79zcx3bfrtyxmh` deleted on the user's word) → `computeimage-e00nsx7k3n11v3kdzv`, vLLM + Speaches pre-pulled |
| Raw vLLM (direct arm) | plan `2195d4dd…`, run `benchraw-20261128-131401`, `https://195.242.30.200:8765/v1/completions`; torn down on the user's word, verified empty |
| Asset pack | `dist/bench-20261128-p2b/assets` (fixture specs byte-identical to Phase 2; binaries rebuilt) |
| Load client | `dist/bench-load-client-20261128-p2b` `944c5d8b…` (records `server_setup_ms`) |
| Stack 1 | campaign `bench-20261128-p2bdir`, plan `42bfd4a7…`, run `s5-20261128-1319-1094`, `serving_check=directory`; torn down on the user's word, verified empty |
| Stack 2 | campaign `bench-20261128-p2blocal`, plan `d16e6c78…`, run `s5-20261128-1605-1fd2`, `serving_check=local`; torn down on the user's word, verified empty |

Both plans differ only in `serving_check`, run IDs and the campaign name (checked field by
field). Both stacks: AWS eu-north-1, `db.m6i.large` (non-burstable, plan 25 D6), m5.xlarge
services, two gateways with `--server-timing`, in-region load client, Nebius eu-north1 L40S
`1gpu-8vcpu-32gb` worker from the same image.

## bench-llm (warm replica, 120 paired sessions, 110 measured per arm, 128 tokens each)

| ms (p50 / p95 / p99) | Phase 2 | Stack 1 `directory` | Stack 2 `local` |
| --- | --- | --- | --- |
| TTFT direct | 45.7 / 47.7 / 48.2 | 47.8 / 49.7 / 50.3 | 47.6 / 50.0 / 50.5 |
| TTFT through the platform | 107.9 / 132.5 / 152.8 | 63.9 / 69.6 / 95.0 | 49.5 / 52.8 / 58.0 |
| **TTFT platform − direct (paired)** | 60.6 / 87.2 / 106.3 | **15.8 / 23.1 / 47.0** | **0.29 / 5.9 / 10.2** |
| tokens/s through the platform, p50 | 110.0 | 111.3 | 110.9 |
| deploy to ready (s) | 164–282 | 214 | 208 |

Gateway Server-Timing setup stages (p50 / p95 ms, n=110):

| Stage | `directory` | `local` |
| --- | --- | --- |
| admission | 11.1 / 14.2 | 10.9 / 13.9 |
| fence | 6.5 / 7.0 | 6.4 / 7.0 |
| ingress_check | 12.5 / 16.2 | 0.001 / 0.005 |
| upstream | 28.3 / 32.0 | 16.3 / 17.3 |
| total | 46.7 / 52.1 | 34.0 / 37.6 |

- Plan 24 A3/A4 (pooled ingress, 6-round-trip admission) took the overhead from ~61 ms to
  ~16 ms p50 with the per-request directory check still on.
- ADR-117's worker-local serving set removes the ~12 ms ingress check and ~12 ms of upstream
  time; the remaining paired overhead is 0.3 ms p50, 10 ms p99.
- Admission and fence are unchanged by the mode, as designed.

## bench-recycle (gpu_echo, restart_after_session, 31 sessions)

| s | Phase 2 | `directory` | `local` |
| --- | --- | --- | --- |
| hang-up → next admitted, p50 / p95 / max | 8.0 / – / – | 10.52 / 10.76 / 11.81 | 10.51 / 10.78 / 10.79 |
| replica ready p50 | – | 9.81 | 9.83 |

Recycle steps p50 (both modes alike): device_baseline 4.46, application_startup 4.80, app_stop
0.41, container_replacement 0.10, gateway_path_probe 0.07–0.11, artifact_verification 0.03.

- **Regression vs Phase 2: about +2.5 s.** The device_baseline step is a steady 4.46 s. The
  likely cause (unverified) is plan 24 B2's release check: `awaitBaseline` runs `nvidia-smi`
  three times per pass with a 1 s poll (`pkg/agent/engine_restart.go`); per-pass timing is not
  exported, so slow `nvidia-smi` calls cannot yet be told apart from slow memory release.
- The local serving set handled all 30 recycles (generation changes) with no refusal.

## bench-llm-recycle (http_llm / vLLM, restart_after_session, 31 sessions)

| s | Phase 2 | `directory` | `local` |
| --- | --- | --- | --- |
| hang-up → next admitted, p50 / p95 / max | 61.3 / – / – | 65.4 / 66.7 / 111.9 | 65.4 / 67.7 / 123.7 |
| replica ready p50 (n) | – | 64.8 (29 of 31) | 64.7 (29 of 31) |

Steps p50 (both modes alike): application_startup 56.9 (vLLM itself), device_baseline 4.49, app_stop
1.29–1.30, container_replacement 1.13, artifact_verification 0.97.

- About +4 s vs Phase 2, again matching the 4.5 s device_baseline step.
- Each mode has one ~2x outlier (111.9 s, 123.7 s) and 29 of 31 ready samples; not
  investigated.
- vLLM startup (56.9 s, `--enforce-eager` per plan 24) is ~87% of the vLLM recycle.

## Incidents

- Bake attempt a: Nebius `compute.image.count` quota (limit 5) at the final image create.
- Stack 2 load client `i-038711246a38ef6ce` never reached Systems Manager Online in 600 s
  (same AMI and subnet worked elsewhere; its IAM role was 10 s old at launch; likely an IAM
  propagation race at SSM agent start, unverified). One reboot → Online in ~30 s; the
  idempotent `client-up` then passed.
- `release_residue_mib` is not in the exported `benchmark.json` files; where it lands was not
  checked, so plan 24 step 5 (resize the 64 MiB tolerance) has no sample yet.

## Not covered

One stack per mode, one campaign each, n=110 TTFT pairs and 30 recycles per mode; no load
beyond one session at a time; no saturation, burst or failover (plan 25 L2).

## Teardown

All torn down 2026-11-28 on the user's word. Independent check afterwards: Nebius
project-e00grpdppr00rfn67esey8 has no instances or disks; AWS eu-north-1 has no EC2 or RDS
instances and only the default VPC. The bake image `computeimage-e00nsx7k3n11v3kdzv` is retained.
