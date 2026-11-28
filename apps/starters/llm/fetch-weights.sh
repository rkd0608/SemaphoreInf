#!/bin/sh
# Download the starter's pinned model revision into ./weights.
set -eu
project=$(CDPATH= cd "$(dirname "$0")" && pwd)
model="Qwen/Qwen2.5-0.5B-Instruct"
revision="7ae557604adf67be50417f59c2c2f167def9a775"
if command -v hf >/dev/null 2>&1; then
	hf download "$model" --revision "$revision" --local-dir "$project/weights"
elif command -v huggingface-cli >/dev/null 2>&1; then
	huggingface-cli download "$model" --revision "$revision" --local-dir "$project/weights"
else
	echo "fetch-weights: install huggingface_hub first: pip install huggingface_hub" >&2
	exit 1
fi
echo "Weights are in $project/weights. Next: sema-app deploy"
