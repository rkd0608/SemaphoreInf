# syntax=docker/dockerfile:1.7
# DRAFT wrapper for Qwen/Qwen3-Omni-30B-A3B-Instruct@26291f793822fb6be9555850f06dfe95f2d7e695, drafted 2026-12-18 by the Plan 39 R6 intake.
# Not reviewed and not built; nothing deploys it. Review REVIEW.md first.
#
# Stock engine: vllm-omni 0.34.0, plus R2's realtime adapter
# (protocol 2026-12-17). Build context: the semafore-engines repo at e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f:
#   git -C semafore-engines checkout e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f
#   docker build -f Dockerfile semafore-engines
# The weights are not in the image: the platform mounts them read-only at /semaphore/artifacts/model
# from the pinned import (artifact-source.json).
FROM docker.io/vllm/vllm-omni:v0.34.0@sha256:PIN_AT_BUILD
COPY engines/realtime /opt/semafore-realtime
RUN pip install --no-cache-dir /opt/semafore-realtime
COPY --chmod=0755 <<'START' /usr/local/bin/semafore-start
#!/bin/sh
# One replica: the stock engine on loopback, the adapter on :8000 (the app's port).
set -eu
vllm serve /semaphore/artifacts/model --served-model-name Qwen/Qwen3-Omni-30B-A3B-Instruct --omni \
  --host 127.0.0.1 --port 8091 --trust-remote-code --tensor-parallel-size 2 &
exec semafore-realtime serve --engine vllm-omni-qwen3-omni --engine-url ws://127.0.0.1:8091/v1/realtime \
  --host 0.0.0.0 --port 8000 --require-claims
START
EXPOSE 8000
CMD ["semafore-start"]
