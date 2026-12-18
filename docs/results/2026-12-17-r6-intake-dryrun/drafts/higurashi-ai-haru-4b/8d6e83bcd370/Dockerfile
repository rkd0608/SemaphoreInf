# syntax=docker/dockerfile:1.7
# DRAFT wrapper for higurashi-ai/Haru-4B@8d6e83bcd3701a76fc27a764965665da1df7da78, drafted 2026-12-18 by the Plan 39 R6 intake.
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
# TODO(review): the lab's vLLM-Omni plugin from its GitHub repo, pinned at the licence evidence commit.
# RUN pip install --no-cache-dir "git+https://github.com/higurashi-ai/Haru@91b2450779f1afdf1a877d7e3ff08c519ab50995"   (check the package path the card's install step uses)
COPY --chmod=0755 <<'START' /usr/local/bin/semafore-start
#!/bin/sh
# One replica: the stock engine on loopback, the adapter on :8000 (the app's port).
set -eu
vllm serve /semaphore/artifacts/model --served-model-name higurashi-ai/Haru-4B --omni \
  --host 127.0.0.1 --port 8091 --trust-remote-code &
exec semafore-realtime serve --engine TODO-no-adapter-binding --engine-url ws://127.0.0.1:8091/v1/realtime \
  --host 0.0.0.0 --port 8000 --require-claims
START
EXPOSE 8000
CMD ["semafore-start"]
