#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
python=infra/validation/.venv/bin/python
case "${1:-}" in
  --freeze|--run|--teardown)
    if [ -z "${SSL_CERT_FILE:-}" ]; then
      SSL_CERT_FILE=$("$python" -c 'import certifi; print(certifi.where())')
      export SSL_CERT_FILE
    fi
    exec tools/with-test-identity.sh "$python" tools/with_staging_auth.py \
      --profile w0-console --expected-account 014498623375 \
      --state-dir dist/r7-retained-20261125/auth -- \
      "$python" infra/validation/r7_retain.py "$@"
    ;;
  *) exec "$python" infra/validation/r7_retain.py "$@" ;;
esac
