#!/bin/sh
# Conformance for the draft higurashi-ai/haru-4b (higurashi-ai/Haru-4B@8d6e83bcd370): R2's suite in sema-bench.
# Run it against a replica you started yourself (local GPU host or a stage replica); this
# script deploys nothing and spends nothing.
#   ./conformance.sh ws://HOST:8000/v1/realtime            # the adapter directly
#   ./conformance.sh 'wss://GATEWAY/v1/realtime?model=higurashi-ai/haru-4b' --via-gateway --auth-env SEMA_API_KEY
# SPEECH_WAV: a 24 kHz mono WAV used as the user's turn (real models need speech, not a tone).
set -eu
URL="${1:?adapter or gateway realtime URL}"
shift
cd "${SEMAFORE_ENGINES:?path to the semafore-engines checkout at e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f}/bench"
exec uv run sema-bench realtime conformance --url "$URL" --model higurashi-ai/haru-4b \
  --speech "${SPEECH_WAV:?24 kHz mono WAV}" --out "results/conformance-catalog-higurashi-ai-haru-4b-20261218.json" "$@"
