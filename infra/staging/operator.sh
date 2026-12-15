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
      -d "{\"organization\":\"$2\",\"app\":\"$3\",\"revision\":\"$4\",\"reuse_prepared\":true}" \
      "$SEMA_API_URL/v1/artifact-preparation/jobs")
    if printf '%s' "$job" | python3 -c '
import json, sys
job = json.load(sys.stdin)["data"]
if not job.get("prepared_at"):
    sys.exit(1)
print(json.dumps({"reused": True, "revision": job["revision"],
                  "artifact_sha256": job["artifact_sha256"], "prepared_at": job["prepared_at"]}))'; then
      exit 0
    fi
    id=$(printf '%s' "$job" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["id"])')
    SEMA_ARTIFACT_JOB_TOKEN=$(printf '%s' "$job" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["token"])')
    export SEMA_ARTIFACT_JOB_TOKEN
    unset job
    # Weights are disk scratch, not credentials: /run is a small RAM-backed filesystem.
    # The CLI serializes, reaps abandoned scratch and removes this job on every outcome.
    install -d -m 0700 /var/lib/semaphore/preparation
    case "$(findmnt -n -o FSTYPE -T /var/lib/semaphore/preparation)" in
      tmpfs|ramfs|'') echo 'artifact preparation requires disk-backed scratch' >&2; exit 2 ;;
    esac
    exec /opt/semaphore/sema-app prepare-artifacts --job "$id" --preparation-scratch /var/lib/semaphore/preparation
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
  call)
    # One operator or worker-status endpoint, for the load harness's staging target.
    case "$2" in GET|PUT|POST) ;; *) echo 'invalid operator method' >&2; exit 2 ;; esac
    case "$3" in
      /v1/operator/*|/v1/worker-enrollment/*) ;;
      *) echo 'operator call outside the operator API' >&2; exit 2 ;;
    esac
    case "$3" in *[!A-Za-z0-9/_.?=\&-]*) echo 'invalid operator path' >&2; exit 2 ;; esac
    if [ "$#" -ge 4 ]; then
      request -X "$2" -H 'Content-Type: application/json' --data-binary "$4" "$SEMA_API_URL$3"
    else
      request -X "$2" "$SEMA_API_URL$3"
    fi
    ;;
  *) echo 'unknown staging operator operation' >&2; exit 2 ;;
esac
