# Semafore engine vllm@0.32-cu129 (pkg/engines/catalog.json, ADR-149).
# Upstream: vllm/vllm-openai:v0.32.0-cu129, pinned by its index digest (proof in pkg/engines/proofs).
# Fix remove-torchcodec: the image ships a torchcodec built for CUDA 13; on a CUDA 12.9 driver its
# import fails (libnvrtc.so.13 missing) and vLLM exits at start-up. vLLM treats torchcodec as
# optional, so the package is removed. Nothing is downloaded: the layer only deletes files.
FROM docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f
RUN set -eu; \
    if command -v uv >/dev/null 2>&1; then uv pip uninstall --system torchcodec; \
    else python3 -m pip uninstall -y torchcodec; fi; \
    python3 -c "import importlib.util, sys; sys.exit(importlib.util.find_spec('torchcodec') is not None)"; \
    python3 -c "import vllm, vllm.entrypoints.openai.api_server"
LABEL ai.semafore.engine="vllm@0.32-cu129" \
      ai.semafore.engine.fixes="remove-torchcodec" \
      ai.semafore.engine.upstream="docker.io/vllm/vllm-openai@sha256:bc0445dac61accbf1c3b17fbb524a71eee0b1b32f55ba45952095e3be8991c3f"
