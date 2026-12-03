#!/bin/sh
set -eu
weights=${VOICE_WEIGHTS:-/semaphore/artifacts}
export HF_HUB_OFFLINE=1
exec python -m moshi.server --port 8998 --host 0.0.0.0 --device cuda \
  --static /app/ready --tokenizer "$weights/tokenizer_spm_32k_3.model" \
  --moshi-weight "$weights/model.safetensors" \
  --mimi-weight "$weights/tokenizer-e351c8d8-checkpoint125.safetensors" \
  --voice-prompt-dir "$weights/voices"
