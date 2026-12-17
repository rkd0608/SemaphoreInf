# Semafore TTS image: vLLM-Omni 0.32.0 on vLLM 0.32.0 (CUDA 12.9), serving Qwen3-TTS at
# /v1/audio/speech. The upstream vllm/vllm-omni:v0.32.0 image is built for CUDA 13
# (CUDA_VERSION=13.0.2) and cannot run on our driver-575 workers, so this starts from the CUDA
# 12.9 vLLM image instead. Upstream: vllm/vllm-openai:v0.32.0-cu129 by index digest, linux/amd64.
# Layer 1 (fix torchcodec-cu129): torchcodec 0.16.0+cu129, hash-pinned (see vllm-0.32-cu129).
# Layer 2: vllm-omni 0.32.0 and every package it adds or changes (requirements-omni.lock),
#   resolved on this base, from PyPI, every file hash-pinned, --no-deps.
# Every layer runs its checks; the build fails unless they pass.
FROM docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f

COPY requirements-torchcodec-cu129.txt requirements-omni.lock check_cuda12.py check_tts.py /tmp/semafore-image/

# UV_OVERRIDE is cleared per command: the base's override file pins NCCL without a hash, which
# hash mode rejects, and with --no-deps it cannot apply. --no-config and first-index keep any uv
# configuration in the base out of the way.
RUN UV_OVERRIDE= UV_INDEX_STRATEGY=first-index uv pip install --system --no-config \
        --no-deps --require-hashes --reinstall \
        --index-url https://download.pytorch.org/whl/cu129 \
        -r /tmp/semafore-image/requirements-torchcodec-cu129.txt \
    && python3 -I /tmp/semafore-image/check_cuda12.py

RUN UV_OVERRIDE= UV_INDEX_STRATEGY=first-index uv pip install --system --no-config \
        --no-deps --require-hashes \
        --index-url https://pypi.org/simple \
        -r /tmp/semafore-image/requirements-omni.lock \
    && python3 -I /tmp/semafore-image/check_cuda12.py \
    && python3 -I /tmp/semafore-image/check_tts.py \
    && rm -rf /tmp/semafore-image /opt/uv/cache/*

LABEL ai.semafore.engine="vllm-omni@0.32-cu129-tts" \
      ai.semafore.engine.fixes="torchcodec-cu129 vllm-omni" \
      ai.semafore.engine.upstream="docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f"
