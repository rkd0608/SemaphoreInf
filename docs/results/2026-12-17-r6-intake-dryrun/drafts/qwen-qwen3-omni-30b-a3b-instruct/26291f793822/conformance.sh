#!/bin/sh
# Conformance for the draft qwen/qwen3-omni-30b-a3b-instruct (Qwen/Qwen3-Omni-30B-A3B-Instruct@26291f793822): R2's suite in sema-bench.
# Run it against a replica you started yourself (local GPU host or a stage replica); this
# script deploys nothing and spends nothing.
#   ./conformance.sh ws://HOST:8000/v1/realtime            # the adapter directly
#   ./conformance.sh 'wss://GATEWAY/v1/realtime?model=qwen/qwen3-omni-30b-a3b-instruct' --via-gateway --auth-env SEMA_API_KEY
# SPEECH_WAV: a 24 kHz mono WAV used as the user's turn (real models need speech, not a tone).
set -eu
URL="${1:?adapter or gateway realtime URL}"
shift
cd "${SEMAFORE_ENGINES:?path to the semafore-engines checkout at e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f}/bench"
exec uv run sema-bench realtime conformance --url "$URL" --model qwen/qwen3-omni-30b-a3b-instruct \
  --speech "${SPEECH_WAV:?24 kHz mono WAV}" --out "results/conformance-catalog-qwen-qwen3-omni-30b-a3b-instruct-20261218.json" "$@"
