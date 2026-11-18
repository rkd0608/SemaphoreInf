#!/bin/sh
# Operator steps that need the control plane's admin token. Run as root on the control instance
# over SSM; the token is read from the root-only tmpfs and passed to curl on stdin, never argv.
#   control-admin.sh status ALLOCATION        (workers enroll themselves, ADR-091)
#   control-admin.sh relay ALLOCATION INSTANCE (manual recovery only)
#   control-admin.sh prepare ORG APP REVISION
set -eu
umask 077
set -a
. /run/semaphore/env
set +a
safe() { case "$1" in *[!A-Za-z0-9._-]* | '') echo "invalid $2" >&2; exit 2 ;; esac; }
api="http://127.0.0.1:8080"
case "${1:-}" in
relay)
  safe "$2" allocation; safe "$3" instance
  exec /opt/semaphore/sema-app worker-relay --allocation "$2" --ssm-instance "$3"
  ;;
status)
  safe "$2" allocation
  printf 'Authorization: Bearer %s\n' "$SEMA_APP_ADMIN_TOKEN" | curl -sf -H @- "$api/v1/worker-enrollment/$2/status"
  ;;
prepare)
  safe "$2" organization; safe "$3" app; safe "$4" revision
  job=$(printf 'Authorization: Bearer %s\n' "$SEMA_APP_ADMIN_TOKEN" | curl -sf -H @- -H 'Content-Type: application/json' \
    -d "{\"organization\":\"$2\",\"app\":\"$3\",\"revision\":\"$4\"}" "$api/v1/artifact-preparation/jobs")
  id=$(printf '%s' "$job" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])')
  SEMA_ARTIFACT_JOB_TOKEN=$(printf '%s' "$job" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["token"])')
  export SEMA_ARTIFACT_JOB_TOKEN
  install -d -m 0700 /run/semaphore/prepare
  /opt/semaphore/sema-app prepare-artifacts --job "$id" --artifact-root /run/semaphore/prepare >/dev/null
  echo prepared
  ;;
*) echo "usage: control-admin.sh status|relay|prepare ..." >&2; exit 2 ;;
esac
