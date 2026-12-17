# Semafore ASR image: vLLM 0.32.0 (CUDA 12.9) serving Whisper at /v1/audio/transcriptions.
# Upstream: vllm/vllm-openai:v0.32.0-cu129, pinned by its index digest, built for linux/amd64.
# Layer 1 (fix torchcodec-cu129, as in vllm-0.32-cu129): torchcodec 0.16.0+cu129 from PyTorch's
#   cu129 index, hash-pinned, replacing PyPI's CUDA 13 build that crashes vLLM on driver 575.
# Layer 2: vLLM's audio extra (av, scipy, soundfile, soxr), which the base does not install,
#   from PyPI, every file hash-pinned in requirements-audio.lock, --no-deps.
# Every layer runs its checks; the build fails unless they pass.
FROM docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f

COPY requirements-torchcodec-cu129.txt requirements-audio.lock check_cuda12.py check_asr.py /tmp/semafore-image/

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
        -r /tmp/semafore-image/requirements-audio.lock \
    && python3 -I /tmp/semafore-image/check_cuda12.py \
    && python3 -I /tmp/semafore-image/check_asr.py \
    && rm -rf /tmp/semafore-image /opt/uv/cache/*

LABEL ai.semafore.engine="vllm@0.32-cu129-asr" \
      ai.semafore.engine.fixes="torchcodec-cu129 audio-extra" \
      ai.semafore.engine.upstream="docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f"
