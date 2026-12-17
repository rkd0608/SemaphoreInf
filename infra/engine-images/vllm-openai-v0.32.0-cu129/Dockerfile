# vLLM v0.32.0 (CUDA 12.9) with the CUDA 12 build of torchcodec (ADR-146).
#
# The upstream image installs torchcodec 0.17.0 from PyPI, whose wheel is built for CUDA 13
# (libtorchcodec_*.so needs libnvrtc.so.13). On a CUDA 12.x driver (our H100 workers run
# 575.57.08, CUDA 12.9) `vllm/multimodal/media/audio.py` then dies with an OSError at import.
# This image changes exactly one thing: it replaces that wheel with torchcodec built by PyTorch
# for cu129, pinned by version and SHA-256 and fetched only from PyTorch's cu129 index.
#
# Base: docker.io/vllm/vllm-openai:v0.32.0-cu129
#   index   sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f
#   amd64   sha256:be7326dd2f0731b3c49bd7c09975b46323733dcac74757aa5d5ada60acdee217 (pinned below)
#   vLLM commit 5df63a7203cdb9328d824a27b682e77c7b9928be, torch 2.13.0+cu129, CUDA 12.9.1,
#   Ubuntu 24.04 FFmpeg 6.1 shared libraries (already in the base; torchcodec supports 4-9).
FROM docker.io/vllm/vllm-openai@sha256:be7326dd2f0731b3c49bd7c09975b46323733dcac74757aa5d5ada60acdee217

COPY requirements-torchcodec-cu129.txt check_cuda12.py /tmp/semafore-image/

# --no-deps: torchcodec has no runtime dependencies, and nothing else may change.
# --index-url (not extra): the wheel can only come from PyTorch's cu129 index.
# --require-hashes: uv refuses any file whose SHA-256 differs from the pinned one.
# UV_OVERRIDE is cleared for this one command: the base's override file pins NCCL without a
# hash, which hash mode rejects, and with --no-deps it could not apply anyway.
RUN UV_OVERRIDE= uv pip install --system --no-deps --require-hashes --reinstall \
        --index-url https://download.pytorch.org/whl/cu129 \
        -r /tmp/semafore-image/requirements-torchcodec-cu129.txt \
    && python3 -I /tmp/semafore-image/check_cuda12.py \
    && rm -rf /tmp/semafore-image /opt/uv/cache/*

LABEL app.semafore.image.base="docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f" \
      app.semafore.image.change="torchcodec==0.16.0+cu129 from download.pytorch.org/whl/cu129" \
      app.semafore.image.cuda="12.9"
