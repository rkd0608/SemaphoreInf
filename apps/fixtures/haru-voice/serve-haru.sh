#!/bin/sh
# Start vLLM-Omni with Haru, Haru's WebSocket server on it, then the session wrapper.
# The weights and the voice clip come from the platform's pinned artifact bundle.
set -eu
artifacts=${HARU_ARTIFACTS:-/semaphore/artifacts}
sessions=${HARU_MAX_SESSIONS:-8}
export HF_HUB_OFFLINE=1 TRANSFORMERS_OFFLINE=1

# Haru's bundled deploy config, with the conversation count this replica declares. The KV
# cache scales with it (the bundled 8 GiB holds two 32k-position conversations; sessions here
# are bounded by the app spec's max_duration_s, so 8k positions, about 18 minutes, suffice).
python3 - "$sessions" <<'PY'
import subprocess, sys, yaml
sessions = int(sys.argv[1])
path = subprocess.check_output(["python3", "-m", "haru_vllm.deploy"], text=True).strip()
config = yaml.safe_load(open(path))
config["duplex_session"]["max_sessions"] = sessions
stage = config["stages"][0]
stage["max_num_seqs"] = sessions
stage["max_model_len"] = 8192
stage["kv_cache_memory_bytes"] = max(2, sessions) * 1024**3
yaml.safe_dump(config, open("/tmp/haru-deploy.yaml", "w"))
PY

vllm serve "$artifacts/model" --omni --served-model-name higurashi-ai/Haru-4B \
  --deploy-config /tmp/haru-deploy.yaml --host 127.0.0.1 --port 8000 &
engine=$!
python3 -m haru.server --backend vllm --vllm-url http://127.0.0.1:8000 \
  --host 127.0.0.1 --port 8998 --max-sessions "$sessions" --time-limit 900 --webrtc off &
demo=$!
python3 /app/session.py --haru http://127.0.0.1:8998 --voice "$artifacts/voice.wav" --port 8080 &
wrapper=$!
# Any of the three exiting ends the replica; the platform restarts it.
while kill -0 "$engine" 2>/dev/null && kill -0 "$demo" 2>/dev/null && kill -0 "$wrapper" 2>/dev/null; do
  sleep 2
done
kill "$engine" "$demo" "$wrapper" 2>/dev/null || true
exit 1
