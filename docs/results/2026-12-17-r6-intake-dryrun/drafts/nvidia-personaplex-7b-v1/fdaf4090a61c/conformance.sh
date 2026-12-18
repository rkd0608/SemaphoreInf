#!/bin/sh
# Conformance for the draft nvidia/personaplex-7b-v1 (nvidia/personaplex-7b-v1@fdaf4090a61c): R2's suite in sema-bench.
# Run it against a replica you started yourself (local GPU host or a stage replica); this
# script deploys nothing and spends nothing.
#   ./conformance.sh ws://HOST:8000/v1/realtime            # the adapter directly
#   ./conformance.sh 'wss://GATEWAY/v1/realtime?model=nvidia/personaplex-7b-v1' --via-gateway --auth-env SEMA_API_KEY
# SPEECH_WAV: a 24 kHz mono WAV used as the user's turn (real models need speech, not a tone).
set -eu
URL="${1:?adapter or gateway realtime URL}"
shift
cd "${SEMAFORE_ENGINES:?path to the semafore-engines checkout at e79666fc3aff9fbffb536cdc1f9ef1dc7ab5de6f}/bench"
exec uv run sema-bench realtime conformance --url "$URL" --model nvidia/personaplex-7b-v1 \
  --speech "${SPEECH_WAV:?24 kHz mono WAV}" --out "results/conformance-catalog-nvidia-personaplex-7b-v1-20261218.json" "$@"
