#!/bin/bash
set -euo pipefail
cd /Users/rakshitdwivedi/SemaphoreInf
r8_python=/Library/Frameworks/Python.framework/Versions/3.11/bin/python3
r8_packet=dist/r8-observation-20261124
if [ -z "${SSL_CERT_FILE:-}" ]; then
  SSL_CERT_FILE=$(infra/validation/.venv/bin/python -c 'import certifi; print(certifi.where())')
  export SSL_CERT_FILE
fi
case "${1:-}" in
  --freeze|--run)
    exec tools/with-test-identity.sh "$r8_python" tools/with_staging_auth.py \
      --profile w0-console --expected-account 014498623375 \
      --state-dir "$r8_packet/shared-terminal-auth" -- \
      "$r8_python" infra/validation/r8_launch.py "$@"
    ;;
  *)
    exec "$r8_python" infra/validation/r8_launch.py "$@"
    ;;
esac
