# Semafore engine vllm@0.32-cu129 (pkg/engines/catalog.json, ADR-146, ADR-147).
# Upstream: vllm/vllm-openai:v0.32.0-cu129, pinned by its index digest; builds use
# --platform linux/amd64 (manifest sha256:be7326dd2f0731b3c49bd7c09975b46323733dcac74757aa5d5ada60acdee217).
# vLLM 0.32.0+cu129 (commit 5df63a7), torch 2.13.0+cu129, CUDA 12.9.1, Ubuntu 24.04 FFmpeg 6.1.
#
# Fix torchcodec-cu129: upstream installs torchcodec 0.17.0 from PyPI, built for CUDA 13
# (libtorchcodec_*.so needs libnvrtc.so.13). On a CUDA 12.x driver (our H100s run 575.57.08,
# CUDA 12.9) `vllm/multimodal/media/audio.py` dies with an OSError at import. This layer replaces
# it with torchcodec 0.16.0+cu129 from PyTorch's cu129 index, pinned by version and SHA-256
# (requirements-torchcodec-cu129.txt), and check_cuda12.py fails the build unless it took.
FROM docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f

COPY requirements-torchcodec-cu129.txt check_cuda12.py /tmp/semafore-image/

# --no-deps: torchcodec has no runtime dependencies, and nothing else may change.
# --index-url (not extra): the wheel can only come from PyTorch's cu129 index.
# --require-hashes: uv refuses any file whose SHA-256 differs from the pinned one.
# UV_OVERRIDE is cleared for this one command: the base's override file pins NCCL without a
# hash, which hash mode rejects, and with --no-deps it could not apply anyway. --no-config and
# first-index keep any uv.toml/pyproject in the base, or its best-match strategy, out of the way.
RUN UV_OVERRIDE= UV_INDEX_STRATEGY=first-index uv pip install --system --no-config \
        --no-deps --require-hashes --reinstall \
        --index-url https://download.pytorch.org/whl/cu129 \
        -r /tmp/semafore-image/requirements-torchcodec-cu129.txt \
    && python3 -I /tmp/semafore-image/check_cuda12.py \
    && rm -rf /tmp/semafore-image /opt/uv/cache/*

LABEL ai.semafore.engine="vllm@0.32-cu129" \
      ai.semafore.engine.fixes="torchcodec-cu129" \
      ai.semafore.engine.upstream="docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f"
