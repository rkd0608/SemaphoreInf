# ADR-146 — Curated vLLM image: CUDA 12 torchcodec for v0.32.0-cu129

Status — accepted 2026-12-17 (user asked for the correct package shipped, no start-up
workaround). Built in CodeBuild and deployed to prod for `reality-quest-vision`; see
[the verification record](../verification/vllm-cu129-torchcodec-20261217.md).

## Context

`reality-quest-vision` (Qwen3-VL-8B on vLLM) runs on Nebius H100 workers whose image pins
driver 575.57.08, so CUDA 12.9 at most (ADR-143). vLLM v0.35 ships only CUDA 13 and was refused
by the driver. The CUDA 12.9 build of v0.32.0
(`vllm/vllm-openai@sha256:bc0445da…1c3f`) then crashed at import: its `torchcodec` 0.17.0 comes
from PyPI, where the wheel is built for CUDA 13 (`libtorchcodec_*.so` needs `libnvrtc.so.13`).
`vllm/multimodal/media/audio.py` imports torchcodec and catches only `ImportError` and
`RuntimeError`; the loader's `OSError` kills the API server before it binds its port.
The rest of the image (torch `2.13.0+cu129`, CUDA 12.9.1) is consistent.

Rejected: deleting or masking torchcodec at start-up (`sh -c`), which hides the defect in every
deployment's command and breaks audio input; NVIDIA forward-compatibility libraries, which need
a host setup we have not verified on our workers (ADR-145 treats them as an explicit opt-in); waiting
for driver 580+ workers (in progress separately), which leaves the game without vision today.

## Decision

1. **A derived image, one change.** `infra/engines/vllm-0.32-cu129/Dockerfile`
   is `FROM` the base's index digest (built with `--platform linux/amd64`) and replaces torchcodec with
   `0.16.0+cu129`, the newest build PyTorch publishes for cu129 (torchcodec 0.16 supports
   torch ≥ 2.11; vLLM at that commit needs ≥ 0.14). It is installed with
   `--index-url https://download.pytorch.org/whl/cu129 --no-deps --require-hashes`, so the
   file can come only from that index and only with the pinned SHA-256. Nothing else changes.
2. **The build proves the fix.** `check_cuda12.py` runs inside the build and fails it unless
   the versions are exact, `vllm.multimodal.media.audio` and `torchcodec.decoders` import, the
   torchcodec core library that actually loaded resolves every dependency (driver libraries
   excepted), and no torchcodec library names a CUDA 13 soname. The buildspec re-runs the
   import on the finished image before pushing.
3. **Built in the cloud, stored in the platform registry.** CodeBuild project
   `semafore-engine-images` (eu-north-1) builds it with a role that can push only to the app's
   repository `prod-sema/<org>/reality-quest-vision`, the ADR-118 layout, so the deploy-time
   ownership check accepts it and the controller mirrors it to the Nebius registry (ADR-112)
   under the same digest. The app pins the digest with a verified image proof.
4. **First entry of the curated engine catalog.** The engine-images work (driver 580+ fleet and
   catalog format) adopts this directory as its first entry; its format may move the files.

## Consequences

- The vision app runs the upstream vLLM build with a correct torchcodec; audio input works.
- torchcodec is one minor version older than upstream's pick (0.16 vs 0.17) until PyTorch
  publishes a newer cu129 build. Bumping it means a new pin, hash, expected version and tag.
- The CodeBuild project, its role and the ECR repository were created by CLI on 2026-12-17;
  they should move into the pipeline Terraform root (not applied here: another session owns
  tonight's Terraform apply).
- When the fleet moves to driver 580+ (CUDA 13), upstream CUDA 13 images run unmodified and
  this image can be retired.
