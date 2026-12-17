# Prod customer run review — 2026-12-16/17 (Reality Quest)

The first night prod ran a real customer workload: Reality Quest's camera mode, served by the
`reality-quest-vision` app (Qwen3-VL-8B on Nebius H100). Prod ran from about 00:22 to 07:37 UTC
on 2026-12-17 and was then torn down at the user's request. Every figure below comes from the
archived data listed at the end. The figures are one night and one app, so treat them as a first
reading, not a benchmark.

## Headline numbers

| Area | Measured |
|---|---|
| Control-plane API | 3,384 requests; 3,349 2xx, 35 4xx (auth 20, not found 10, conflict 3, bad request 2), **0 5xx**. Latency p50 5 ms, p95 15 ms, p99 86 ms; the slowest (13-55 s) are status long-polls. |
| Replica starts | 60 starts, **45 failed** (fleet summaries). All failures were image/driver incompatibility (CUDA 13 libraries on a CUDA 12.9 driver, then a CUDA 13 torchcodec). |
| Cold start, fresh H100 (successful start) | **19 m 22 s** total: boot and join 1 m 42 s, weights 4 m 47 s (17.5 GB, about 61 MB/s), image pull 9 m 44 s, container and checks 1 m 26 s, model load 1 m 43 s. Weight preparation 0 s (reuse worked). |
| Model latency once serving | Simple image+text 237 ms; the game's structured request (454 prompt, 48 completion tokens) 630 ms; session grant 133 ms. |
| Customer traffic | 193 sessions in 7 minutes (one per camera frame), all served by the new revision; the game rejected them as late against its 1.5 s end-to-end budget. |
| Gateway refusals | 7 `capacity_busy` (no replica behind the active revision), 11 `context canceled` (client deadline hit), 1 `app suspended`. No gateway errors. |

## Where we are strong

- **The control plane is solid.** No 5xx across 3,384 API calls; p99 under 100 ms.
- **Failure handling worked in production.** The crash-loop guard (ADR-144) stopped the broken
  revision after three identical failures and released its H100. Start-failure output capture
  named the real cause (`libnvrtc.so.13` loaded by torchcodec) without anyone logging into a GPU.
- **Weight handling.** A 17.5 GB model imported and verified; the second revision reused the
  prepared weights in 0 s.
- **Serving speed once warm** is competitive: about 0.6 s for a structured vision answer on one H100.
- **Release machinery.** Several releases, Terraform applies and a relay recovery in one night,
  with rollback working when a release failed.

## Where we fall short

1. **Image and driver compatibility (biggest).** 75% of starts failed. The upstream vLLM images
   assume CUDA 13; our workers run driver 575 / CUDA 12.9. Fixes exist but are not all live:
   the CUDA preflight (ADR-145, live), a fixed cu129 image (built, served the app), curated
   engine images and an R595 driver fleet (branch, unmerged).
2. **Cold start is 20 minutes.** Half is an uncached 11 GB image pull, then a 61 MB/s weight
   download that runs before the pull instead of alongside it. Suspend deletes the machine, so
   every resume starts cold. Work is merged on main (`8b3dc70`) but unreleased and unmeasured.
3. **Rollout state was confusing.** The fixed revision was ready at 06:27 but not active until
   06:35; the game got `capacity_busy` meanwhile. Resuming an app also restarted its broken
   revision on an extra H100 for about 19 minutes.
4. **We cannot see request outcomes.** The gateway logs only refusals: no success count, no
   per-request latency, no tokens, no GPU utilisation. API metrics collapse every route to
   `/v1/orgs/`. Log-based alarms were blind all night because shipped lines were wrapped
   (fixed in `1dc4202`, never released).
5. **Usage metering under-records about 60x.** Sessions show about 10 ms each against about
   630 ms real requests; the night totals 0.03 session-minutes. Billing on this would be wrong.
6. **Customer fit.** The game needs a 1.5 s round trip and mints a grant per frame; one app per
   GPU means three H100s for one game's three small models; the speech models' request shapes
   did not match stock servers (TTS `stream_format` and `instructions`).

## Suggested order when prod returns

1. Release what is already merged (log shipping, cold-start work) and fix session metering.
2. Gateway request metrics: count, status, latency percentiles, tokens; per-route API metrics;
   GPU utilisation from workers.
3. Curated engine images on a platform-owned registry; pre-load them into the worker image.
4. Overlap image pull and weight download; find the 61 MB/s cap; optional warm pool.
5. Make promote explicit and visible in `deploy` and the console; never restart a revision the
   guard has marked failed.
6. Several small models per GPU (ASR/TTS-sized apps).

## What was kept

- Database: `prod-db-teardown-20261217` (manual, before teardown), `prod-db-final` (Terraform
  final snapshot), `prod-db-final-20261216` (copy of the earlier final snapshot).
- Disks: `prod-analytics-teardown-20261217` (ClickHouse), `prod-api-teardown-20261217`,
  `prod-controller-teardown-20261217`.
- `s3://semafore-archive-014498623375/`: `logs/2026-12-17/` (API, controller, gateway, release
  and engine-build logs) and `data/2026-12-17/` (14 days of CloudWatch metrics, per-session usage
  CSV, app diagnostics, status, deployments, game logs, game image tags).
- The prod artifacts bucket and the org-secrets KMS key (kept by `down`), the vision app's ECR
  image (11 GB), Nebius worker images, registry and bucket.
