# Curated engine images

Derived engine images that Semafore builds, verifies and pins, so an app never runs an upstream
image with a known incompatibility on our fleet ([ADR-146](../../docs/adr/0146-vllm-cu129-torchcodec-image.md)).
Each directory is one image: a `Dockerfile` `FROM` an upstream digest, hash-pinned changes, and
a build-time check that fails the build if the fix did not take.

## `vllm-openai-v0.32.0-cu129`

| | |
| --- | --- |
| Base | `docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f` (`v0.32.0-cu129`, amd64 manifest `sha256:be7326dd…e217`) |
| Base contents | vLLM `0.32.0+cu129` (commit `5df63a7`), torch `2.13.0+cu129`, CUDA 12.9.1, Ubuntu 24.04 FFmpeg 6.1, torchcodec `0.17.0` from PyPI (CUDA 13 build) |
| Change | torchcodec `0.16.0+cu129` from `https://download.pytorch.org/whl/cu129`, SHA-256 `1d103c30…f7f2c`, `--no-deps --require-hashes` |
| Why | torchcodec 0.17.0's libraries need `libnvrtc.so.13`; on driver 575 (CUDA 12.9) `vllm.multimodal.media.audio` fails to import with an `OSError` vLLM does not catch, so the server exits |
| Build check | `check_cuda12.py`: exact versions, the failing import, the loaded torchcodec core resolves every library, and no torchcodec library names a CUDA 13 soname |
| Image | `014498623375.dkr.ecr.eu-north-1.amazonaws.com/prod-sema/<org>/reality-quest-vision@sha256:893ad97e9a16d0eacf0846746879a98bab2d0d72df2f0d90062522373b3583ea` (tag `v0.32.0-cu129-tc0.16.0-1`); build log and prod smoke in [the verification record](../../docs/verification/vllm-cu129-torchcodec-20261217.md) |

## Rebuild

Builds run in AWS CodeBuild (`semafore-engine-images`, eu-north-1), never on a laptop: the base
is 11 GB compressed. The project's role may push only to the repositories its policy names.

```bash
AWS_PROFILE=w0-run AWS_REGION=eu-north-1 python3 infra/engine-images/codebuild.py \
  vllm-openai-v0.32.0-cu129 \
  --repository 014498623375.dkr.ecr.eu-north-1.amazonaws.com/prod-sema/ORG/APP \
  --tag v0.32.0-cu129-tc0.16.0-N
```

`codebuild.py` sends the image directory as a deterministic tarball with its SHA-256; the
buildspec checks the hash, logs the base's package versions, builds, re-runs the import check on
the finished image, and pushes. Tags are immutable, so bump `N` for a rebuild. Then pin and
verify the digest with `sema-app image publish --image REPO@sha256:… --proof-out image-proof.json`.

Placements with their own registry (Nebius) receive the image through the controller's mirror
(ADR-112) under the same digest; nothing else needs copying.

## One-time AWS setup (done 2026-12-17 by CLI; to be moved into Terraform)

- ECR repository `prod-sema/<org>/<app>` with the API's settings (immutable tags, scan on push,
  AES-256, `managed-by`/`semaphore-org`/`semaphore-app` tags, untagged-expiry lifecycle).
- IAM role `semafore-engine-images-build` (trust: CodeBuild in this account), inline policy
  `PushEngineImage`: CodeBuild logs, `ecr:GetAuthorizationToken`, push and read on that one
  repository ARN.
- CodeBuild project `semafore-engine-images`: `aws/codebuild/standard:7.0`,
  `BUILD_GENERAL1_LARGE`, privileged (Docker), no source, 120-minute timeout.

To bump a version: change the pin and its hash in `requirements-*.txt`, `EXPECTED` in
`check_cuda12.py`, the Dockerfile label, and the tag.
