# reality-quest-vision on vLLM v0.32.0-cu129 with CUDA 12 torchcodec — 2026-12-17

Prod evidence for [ADR-146](../adr/0146-vllm-cu129-torchcodec-image.md). Image files:
[`infra/engines/vllm-0.32-cu129/`](../../infra/engines/vllm-0.32-cu129/).

## Image

The serving image was built from commit `4a979c0`, whose Dockerfile named the amd64 manifest
`be7326dd…` and had no `ai.semafore.engine*` labels. The Dockerfile now in
`infra/engines/vllm-0.32-cu129/` is the catalog form (FROM the index digest `bc0445da…`, built for
`linux/amd64`, so the same base layers; catalog labels; fix id `torchcodec-cu129`). Its first
build goes to the platform-owned public repository ADR-149 calls for, once the user approves that
repository; until then the catalog entry stays `pending_build` and the app keeps the image below.

| | |
| --- | --- |
| Reference | `014498623375.dkr.ecr.eu-north-1.amazonaws.com/prod-sema/org_9fefc74a0f0bc9bb2c51049f4516d210037b602909609d8fe885b756b6b522be/reality-quest-vision@sha256:893ad97e9a16d0eacf0846746879a98bab2d0d72df2f0d90062522373b3583ea` |
| Tag | `v0.32.0-cu129-tc0.16.0-1` (immutable) |
| Config digest | `sha256:39ad73a50bb918d730984b141b425e99f177ac32a7c4b8abe0334d74911de0e9`, `linux/amd64` (from `sema-app image publish --image`) |
| Base | `vllm/vllm-openai@sha256:be7326dd2f0731b3c49bd7c09975b46323733dcac74757aa5d5ada60acdee217` (amd64 of index `sha256:bc0445da…1c3f`) |
| Build | CodeBuild `semafore-engine-images:bfb6bef2-bbec-4925-ae7e-319167ca3c68`, source tarball SHA-256 `b9149a1a9143861d5a52a257ea2a7e4fcd4152d9ee92b2209427d94188cd7ff6`, 05:51–06:03 UTC |

Build log, base: `torch==2.13.0+cu129 torchcodec==0.17.0 vllm==0.32.0+cu129`.
Build log, derived image (`check_cuda12.py`): torch `2.13.0+cu129` (CUDA 12.9), torchcodec
`0.16.0+cu129`; loaded `libtorchcodec_core6.so` (FFmpeg 6), `libtorchcodec_custom_ops6.so`,
`libtorchcodec_image.so` (the library that needed `libnvrtc.so.13` before),
`libtorchcodec_pybind_ops.so`; every CUDA library resolves to a `.so.12` (or cuFFT `.so.11`,
cuRAND `.so.10`) from torch's NVIDIA wheels; no torchcodec library names a CUDA 13 soname;
`check_cuda12: OK`. On the finished image: `import torchcodec, vllm.multimodal.media.audio` →
`import ok 0.16.0+cu129`.

Earlier attempts, kept for the record: build `a27cbb73` failed on the base's `UV_OVERRIDE` in
hash mode; `0ecf0bda` and `b38709fd` failed the check itself, which was too strict about
libraries for other FFmpeg majors and torchcodec's own sibling library. No image was pushed by
any failed build.

## Deploy

- Installed CLI `v0.1.3`: `sema-app deploy --no-build` refused to update a running app, so the
  change was staged: `deployment stage --spec app.json --image-proof image-proof.json
  --idempotency-key rq-vision-tc016-20261217-1` → operation
  `dep_d2ac97b8f05330d246d0760ad856bed4ebc3422a076f8fcd79e96980b77d8e63`, revision
  `rev_4c3af4efe0a42f2c14c6476c9884c644f90ffa698078d50d0eaed42db8d56548`.
- The app had been suspended after the earlier crash loop; `app resume` at 06:07 let the
  candidate start. It also started a worker for the old active revision `rev_ad18a5fa…`, which
  crashed three times and was released by the crash-loop guard at 06:26 (one extra H100 for
  about 19 minutes).
- Candidate timeline (UTC): allocation 06:07:46 → agent joined 06:09:28 → weights verified
  06:14:15 → image pulled through the Nebius mirror by 06:23:59 → application start-up
  06:25:25 → **ready 06:27:08**, gateway path healthy. The operation reached `promoted`; the app
  is `active`, admission `open`, traffic `serving`, 1 ready replica on `rev_4c3af4ef…`.

## Smoke

`sema-app connect --app reality-quest-vision --body @smoke-body.json`: one OpenAI chat
completion with a 224×224 PNG (red disc on white) as `image_url` and the question "What shape
is in this image, and what colour is it?" Reply: **"The image shows a red circle."**
(`finish_reason: stop`, 93 prompt + 8 completion tokens, `system_fingerprint
vllm-0.32.0-09ecb415`); grant 137 ms, first output 332 ms, total 335 ms.

## Local files (`~/rq`, not in the repo)

`app.json` now pins the digest above (backup `app.json.bak-pre-tc016`); `image-proof.json` is
the new proof (previous one at `image-proof.json.bak-pre-tc016`).
