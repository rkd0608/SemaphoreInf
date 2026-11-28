#!/bin/sh
# Stream one completion from the deployed app. sema-app connect gets a one-use session grant,
# sends the request, prints tokens as they arrive, and reports the timings.
set -eu
cd "$(dirname "$0")"
exec sema-app connect --body '{"model":"{{APP}}","prompt":"Explain why the sky is blue in two sentences:","max_tokens":64,"temperature":0,"stream":true}' "$@"
