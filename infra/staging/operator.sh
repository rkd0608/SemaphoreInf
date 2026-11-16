#!/bin/sh
# Loaded into a transient root service on the API node, with its runtime environment.
set +x
set -eu
umask 077
export SEMA_API_URL=http://127.0.0.1:8080

safe() {
  case "$1" in ''|*[!A-Za-z0-9._-]*) echo 'invalid operator identifier' >&2; exit 2 ;; esac
}
request() {
  printf 'Authorization: Bearer %s\n' "$SEMA_APP_ADMIN_TOKEN" | curl -fsS --max-time 30 -H @- "$@"
}
case "$1" in
  prepare)
    safe "$2"; safe "$3"; safe "$4"
    job=$(request -H 'Content-Type: application/json' \
      -d "{\"organization\":\"$2\",\"app\":\"$3\",\"revision\":\"$4\"}" \
      "$SEMA_API_URL/v1/artifact-preparation/jobs")
    id=$(printf '%s' "$job" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])')
    SEMA_ARTIFACT_JOB_TOKEN=$(printf '%s' "$job" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["token"])')
    export SEMA_ARTIFACT_JOB_TOKEN
    unset job
    install -d -m 0700 /run/semaphore-service/prepare
    exec /opt/semaphore/sema-app prepare-artifacts --job "$id" --artifact-root /run/semaphore-service/prepare
    ;;
  enroll)
    safe "$2"; safe "$3"
    exec /opt/semaphore/sema-app worker-relay --allocation "$2" --ssm-instance "$3"
    ;;
  status)
    safe "$2"
    request "$SEMA_API_URL/v1/worker-enrollment/$2/status"
    ;;
  observe)
    request -H 'Content-Type: application/json' --data-binary "$2" \
      "$SEMA_API_URL/v1/operator/session-timing"
    ;;
  *) echo 'unknown staging operator operation' >&2; exit 2 ;;
esac
