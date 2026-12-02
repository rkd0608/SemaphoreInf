#!/bin/bash
# Local CPU verification for Plan 28 imports, prepared lifecycle, load, or product.
# Run from an ordinary operator terminal; no cloud credentials or services are used.
set -euo pipefail
# Owner access must survive even a caller shell whose umask removes owner bits.
umask 077
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
pgbin=${SEMA_LOCAL_PG_BIN:-/opt/homebrew/opt/postgresql@17/bin}
prepared=${SEMA_VERIFY_PREPARED_CPU:-0}
load=${SEMA_VERIFY_LOAD:-0}
product=${SEMA_VERIFY_PRODUCT:-0}
private_minio=${SEMA_VERIFY_PRIVATE_MINIO:-0}
scratch=${SEMA_VERIFY_SCRATCH_ROOT:-/tmp}
if [[ ! "$scratch" =~ ^/[[:alnum:]_./-]+$ ]] || [ ! -d "$scratch" ] || [ ! -w "$scratch" ]; then
  echo 'SEMA_VERIFY_SCRATCH_ROOT must be an existing writable absolute directory without spaces or URL metacharacters.' >&2
  exit 2
fi
case "$prepared" in 0|1) ;; *) echo 'SEMA_VERIFY_PREPARED_CPU must be 0 or 1.' >&2; exit 2 ;; esac
case "$load" in 0|1) ;; *) echo 'SEMA_VERIFY_LOAD must be 0 or 1.' >&2; exit 2 ;; esac
case "$product" in 0|1) ;; *) echo 'SEMA_VERIFY_PRODUCT must be 0 or 1.' >&2; exit 2 ;; esac
case "$private_minio" in 0|1) ;; *) echo 'SEMA_VERIFY_PRIVATE_MINIO must be 0 or 1.' >&2; exit 2 ;; esac
if (( prepared + load + product > 1 )); then
  echo 'Select one local rehearsal mode.' >&2
  exit 2
fi
if [ ! -x "$pgbin/initdb" ]; then
  echo 'PostgreSQL 17 binaries are required; set SEMA_LOCAL_PG_BIN to their directory.' >&2
  exit 2
fi
if [ "$prepared" = 1 ]; then
  space_args=()
  if [ "$private_minio" = 1 ]; then space_args=(--private-minio); fi
  python3 tools/plan28_prepared_cleanup.py space "$scratch" "${space_args[@]}"
  minio=${SEMA_LOCAL_MINIO_BIN:-$root/dist/localstack/bin/minio}
  if [ ! -x "$minio" ]; then echo 'A local MinIO binary is required for the prepared CPU rehearsal.' >&2; exit 2; fi
fi
if [ "$prepared" = 1 ] || [ "$product" = 1 ]; then
  docker version --format '{{.Server.Version}}' >/dev/null
  image=$(python3 -c 'import base64,hashlib,json; p=json.load(open("apps/starters/websocket/image-proof.json")); print("python@sha256:"+hashlib.sha256(base64.b64decode(p["root"])).hexdigest())')
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    echo "The pinned CPU fixture image must already be cached: $image" >&2
    exit 2
  fi
fi
if [ "$product" = 1 ] && [ ! -x console/node_modules/.bin/vitest ]; then
  echo 'Product rehearsal needs the installed Console test dependencies.' >&2
  exit 2
fi
jobdir=$(mktemp -d "$scratch/sema-public-import-verification.XXXXXX")
chmod 700 "$jobdir"
export TMPDIR="$jobdir"
minio_pid=''
registry_host=''
jobid="plan28-public-import-terminal-$(date -u +%Y%m%dT%H%M%SZ)-$$"
writer=$(python3 tools/agent_harness.py status | python3 -c 'import json,sys; s=json.load(sys.stdin); assert s["owner"], "No recorded writer"; print(s["owner"])')
# Only curated local-job bookkeeping is changed, under the coordinator lock.
python3 -c 'import datetime,json,pathlib,sys
sys.path.insert(0,str(pathlib.Path(sys.argv[1])/'"'"'tools'"'"'))
import agent_harness as h
root=pathlib.Path(sys.argv[1]);writer,jobid,jobdir=sys.argv[2:]
with h.locked(root) as control:
    if control['"'"'owner'"'"']!=writer:raise SystemExit('"'"'Writer changed; verification not started'"'"')
    p=h.local_path(root,h.STATE);s=json.loads(p.read_text())
    s['"'"'active_resources'"'"'].append({'"'"'id'"'"':jobid,'"'"'kind'"'"':'"'"'local'"'"','"'"'owner'"'"':writer,'"'"'identifier'"'"':jobdir,'"'"'deadline'"'"':(datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(minutes=30)).isoformat(),'"'"'cleanup'"'"':'"'"'verify_public_import_jobs.sh EXIT trap stops private PostgreSQL/MinIO and checks its recorded workers and Docker labels before settling this exact job'"'"'})
    s['"'"'safe_to_handoff'"'"']=False
    h.atomic(p,json.dumps(s,indent=2,ensure_ascii=False)+'"'"'\n'"'"')
' "$root" "$writer" "$jobid" "$jobdir"
finish() {
  status=$?
  trap - EXIT
  cleanup_ok=1
  if [ -n "$minio_pid" ]; then
    if kill -0 "$minio_pid" 2>/dev/null; then kill "$minio_pid" 2>/dev/null || true; fi
    for attempt in {1..100}; do
      if ! kill -0 "$minio_pid" 2>/dev/null; then break; fi
      sleep 0.1
    done
    if kill -0 "$minio_pid" 2>/dev/null; then cleanup_ok=0; else wait "$minio_pid" 2>/dev/null || true; fi
  fi
  if [ -s "$jobdir/pg/postmaster.pid" ]; then
    if ! "$pgbin/pg_ctl" -D "$jobdir/pg" -m fast -w stop >>"$jobdir/postgres.log" 2>&1; then
      echo "Database cleanup unresolved. Job remains registered: $jobdir" >&2
      cleanup_ok=0
    fi
  fi
  if [ -s "$jobdir/pg/postmaster.pid" ]; then cleanup_ok=0; fi
  if [ "$prepared" = 1 ] && [ "$private_minio" = 1 ]; then
    if ! python3 tools/plan28_prepared_cleanup.py storage-close "$jobdir" >"$jobdir/storage-cleanup.json" 2>"$jobdir/storage-cleanup.err"; then cleanup_ok=0; fi
  fi
  if [ "$prepared" = 1 ]; then
    if ! python3 tools/plan28_prepared_cleanup.py cleanup "$jobdir" >"$jobdir/worker-cleanup.json" 2>"$jobdir/worker-cleanup.err"; then cleanup_ok=0; fi
    if ! python3 tools/plan28_prepared_cleanup.py registry "$jobid" "$registry_host" >"$jobdir/registry-cleanup.json" 2>"$jobdir/registry-cleanup.err"; then cleanup_ok=0; fi
  fi
  if [ "$product" = 1 ] && [ -f "$jobdir/product-containers-before" ]; then
    if docker ps -aq --filter label=semaphore.local-app=my-app | LC_ALL=C sort >"$jobdir/product-containers-after" &&
      [ -z "$(LC_ALL=C comm -13 "$jobdir/product-containers-before" "$jobdir/product-containers-after")" ]; then
      echo '{"clean":true}' >"$jobdir/product-cleanup.json"
    else
      echo "Product Docker cleanup unresolved: $jobdir" >&2
      cleanup_ok=0
    fi
  fi
  if [ "$cleanup_ok" -ne 1 ]; then
    echo "Local cleanup unresolved; registration remains active. Results: $jobdir" >&2
    echo 90 >"$jobdir/exit-code"
    exit 90
  fi
  echo "Results: $jobdir"
  echo "$status" > "$jobdir/exit-code"
  python3 tools/agent_harness.py settle-local --job "$jobid" --session "$writer" || exit 92
  echo "$status" > "$jobdir/exit-code"
  if [ "$status" -ne 0 ]; then
    for log in "$jobdir/initdb.log" "$jobdir/postgres.log" "$jobdir/tests.jsonl" "$jobdir/loadtests.jsonl" "$jobdir/capacity-python.log" "$jobdir/prepared-tests.jsonl" "$jobdir/storage-probe.jsonl" "$jobdir/session-comparison.jsonl" "$jobdir/worker-path-faults.jsonl" "$jobdir/worker-kill-load.jsonl" "$jobdir/database-failover.jsonl" "$jobdir"/delivery-*.jsonl "$jobdir/admission.jsonl" "$jobdir/rollout.jsonl" "$jobdir/continuity.jsonl" "$jobdir/refusals.jsonl" "$jobdir"/product-*.jsonl "$jobdir/product-console.log"; do
      if [ -f "$log" ]; then echo "Recent output: $log"; tail -n 20 "$log"; fi
    done
  fi
  echo "Verification exit code: $status"
  echo "Results: $jobdir"
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
if [ "$product" = 1 ]; then
  docker ps -aq --filter label=semaphore.local-app=my-app | LC_ALL=C sort >"$jobdir/product-containers-before"
fi
# Record source identities so edits made while tests run cannot be mistaken for exact-diff proof.
python3 -c 'import hashlib,json,pathlib,sys
files=[pathlib.Path(n) for n in ("tools/verify_public_import_jobs.sh","tools/plan28_prepared_cleanup.py","tools/tests/test_plan28_prepared_cleanup.py","infra/validation/rds_failover_evidence.py","infra/validation/tests/test_rds_failover_evidence.py","go.mod","go.sum","apps/examples/echo.json","apps/starters/websocket/image-proof.json")]
files.extend(p for p in pathlib.Path("infra/localstack").rglob("*") if p.is_file() and p.suffix in (".py",".json"))
if sys.argv[2]=="1":
    files.extend(map(pathlib.Path, ("docs/quickstart.md","tools/install.sh","console/package.json","console/package-lock.json","console/vite.config.ts","console/tsconfig.json")))
    for base in ("apps/starters","console/src","console/dev"):
        files.extend(p for p in pathlib.Path(base).rglob("*") if p.is_file() and not p.name.startswith("."))
for base in ("pkg","cmd","apps/clients","infra/migrations"):
    files.extend(p for p in pathlib.Path(base).rglob("*") if p.is_file() and p.suffix in (".go",".sql",".mjs",".html",".json"))
pathlib.Path(sys.argv[1]).write_text(json.dumps({str(p):hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(files)},indent=2)+'"'"'\n'"'"')
' "$jobdir/source-before.json" "$product"
minio_backend="$jobdir/minio-data"
if [ "$prepared" = 1 ] && [ "$private_minio" = 1 ]; then
  python3 tools/plan28_prepared_cleanup.py storage-create "$jobdir" >"$jobdir/storage-created.json"
  minio_backend="$jobdir/minio-volume/data"
fi
"$pgbin/initdb" -D "$jobdir/pg" -A trust -U sematest --no-locale -E UTF8 >"$jobdir/initdb.log" 2>&1
if [ "$prepared" = 1 ]; then
  read -r pgport miniport consoleport < <(python3 -c 'import socket; sockets=[socket.socket() for _ in range(3)]; [s.bind(("127.0.0.1",0)) for s in sockets]; print(*(s.getsockname()[1] for s in sockets)); [s.close() for s in sockets]')
  "$pgbin/pg_ctl" -D "$jobdir/pg" -l "$jobdir/postgres.log" -o "-k '' -p $pgport -c listen_addresses=127.0.0.1 -c shared_memory_type=mmap -c dynamic_shared_memory_type=mmap" -w start
  export SEMA_TEST_PG="postgresql://sematest@127.0.0.1:$pgport/postgres?sslmode=disable"
  export MINIO_ROOT_USER="sema-local-test"
  export MINIO_ROOT_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
  export MINIO_UPDATE=off MINIO_BROWSER=off
  mkdir -p -m 700 "$minio_backend" "$jobdir/minio-certs"
  "$minio" server --address "127.0.0.1:$miniport" --console-address "127.0.0.1:$consoleport" --certs-dir "$jobdir/minio-certs" "$minio_backend" >"$jobdir/minio.log" 2>&1 &
  minio_pid=$!
  echo "$minio_pid" >"$jobdir/minio.pid"
  python3 -c 'import sys,time,urllib.request
opener=urllib.request.build_opener(urllib.request.ProxyHandler({}))
for attempt in range(100):
    try:
        with opener.open(sys.argv[1]+"/minio/health/ready",timeout=1) as r:
            if r.status==200:raise SystemExit(0)
    except OSError:pass
    time.sleep(.2)
raise SystemExit("Local MinIO did not become ready; inspect its private log.")' "http://127.0.0.1:$miniport"
  export SEMA_TEST_MINIO="http://127.0.0.1:$miniport"
else
  pgport=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')
  "$pgbin/pg_ctl" -D "$jobdir/pg" -l "$jobdir/postgres.log" -o "-k '' -p $pgport -c listen_addresses=127.0.0.1 -c shared_memory_type=mmap -c dynamic_shared_memory_type=mmap" -w start
  export SEMA_TEST_PG="postgresql://sematest@127.0.0.1:$pgport/postgres?sslmode=disable"
fi
export GOCACHE="${SEMA_VERIFY_GO_CACHE:-$jobdir/go-cache}"
if [ "$prepared" = 1 ]; then
  unset SEMA_TEST_APP_BINARY
  go test -json -race -count=1 ./pkg/appartifact -run '^TestMinIOVersionedArtifactPreparation$' >"$jobdir/storage-probe.jsonl" 2>&1
  go build -o "$jobdir/sema-app" ./cmd/sema-app >"$jobdir/build.log" 2>&1
  export SEMA_TEST_PG_BIN="$pgbin" SEMA_TEST_APP_BINARY="$jobdir/sema-app" SEMA_TEST_DOCKER=1 SEMA_TEST_CAPACITY_COLLECTOR=1 SEMA_CAPACITY_EVIDENCE_DIR="$jobdir"
  registry_image='registry@sha256:6c5666b861f3505b116bb9aa9b25175e71210414bd010d92035ff64018f9457e'
  registry_id=$(docker run -d --rm --pull never --label "semaphore.plan28-job=$jobid" -p 127.0.0.1::5000 "$registry_image")
  registry_host=$(docker port "$registry_id" 5000/tcp)
  export SEMA_TEST_DELIVERY_REGISTRY="$registry_host"
  python3 -c 'import sys,time,urllib.error,urllib.request
for attempt in range(50):
    try:
        with urllib.request.urlopen("http://"+sys.argv[1]+"/v2/",timeout=1) as response:
            if response.status==200:raise SystemExit(0)
    except OSError:pass
    time.sleep(.2)
raise SystemExit("Disposable registry did not become ready")' "$registry_host"
  # Docker Desktop exposes the published port to the client host. Docker pulls
  # originate from the daemon's Linux host, which has a separate loopback.
  if [ "$(docker info --format '{{.OperatingSystem}}')" = 'Docker Desktop' ]; then
    registry_ip=$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$registry_id")
    registry_port=${registry_host##*:}
    registry_relay=$(docker run -d --rm --pull never --platform linux/amd64 --network host \
      --label "semaphore.plan28-job=$jobid" "$image" python -u -c '
import ipaddress, select, socket, socketserver, sys

class RegistryRelay(socketserver.BaseRequestHandler):
    def handle(self):
        with socket.create_connection((str(ipaddress.IPv4Address(sys.argv[1])), 5000), timeout=10) as upstream:
            upstream.settimeout(30)
            pair = {self.request: upstream, upstream: self.request}
            readable = list(pair)
            while readable:
                ready, _, _ = select.select(readable, [], [], 30)
                if not ready:
                    return
                for sender in ready:
                    data = sender.recv(65536)
                    if data:
                        pair[sender].sendall(data)
                    else:
                        pair[sender].shutdown(socket.SHUT_WR)
                        readable.remove(sender)

with socketserver.ThreadingTCPServer(("127.0.0.1", int(sys.argv[2])), RegistryRelay) as server:
    server.serve_forever()' "$registry_ip" "$registry_port")
    docker exec "$registry_relay" python -c '
import sys,time,urllib.request
for attempt in range(40):
    try:
        with urllib.request.urlopen("http://127.0.0.1:"+sys.argv[1]+"/v2/",timeout=1) as r:
            if r.status==200:raise SystemExit(0)
    except OSError:pass
    time.sleep(.2)
raise SystemExit("Docker daemon loopback registry relay did not become ready")' "$registry_port"
  fi
  python3 -c 'import hashlib,json,pathlib,subprocess,sys
job=pathlib.Path(sys.argv[1]);cli=job/"sema-app";mini=pathlib.Path(sys.argv[2])
record={"cpu_only":True,"compiled_cli_sha256":hashlib.sha256(cli.read_bytes()).hexdigest(),"minio_sha256":hashlib.sha256(mini.read_bytes()).hexdigest(),"image":sys.argv[3],"go_version":subprocess.check_output(["go","version"],text=True).strip()}
(job/"runtime-pins.json").write_text(json.dumps(record,indent=2)+"\n")' "$jobdir" "$minio" "$image"
  go test -json -race -count=1 -timeout=5m ./pkg/appapi \
    -run '^TestPgDockerPreparedDeployToFirstUseful$' >"$jobdir/delivery-timing.jsonl" 2>&1
  go test -json -race -count=1 -timeout=9m ./pkg/appapi \
    -run '^TestPgDockerSessionPathComparison$' >"$jobdir/session-comparison.jsonl" 2>&1
  go test -json -race -count=1 -timeout=9m ./pkg/appapi \
    -run '^TestPgDockerWorkerPathFaults$' >"$jobdir/worker-path-faults.jsonl" 2>&1
  go test -json -race -count=1 -timeout=12m ./pkg/appapi \
    -run '^TestPgDockerWorkerKillLoad$' >"$jobdir/worker-kill-load.jsonl" 2>&1
  go test -json -race -count=1 -timeout=10m ./pkg/appapi -run '^TestPgHostedArtifactUploadOnMinIO$' >"$jobdir/prepared-tests.jsonl" 2>&1
  go test -json -race -count=1 -timeout=12m ./pkg/appapi \
    -run '^TestPgDockerDatabaseFailover$' >"$jobdir/database-failover.jsonl" 2>&1
  python3 tools/plan28_prepared_cleanup.py joins "$jobdir" >"$jobdir/collector-rehearsal.json"
  go test -json -race -count=1 -timeout=3m ./pkg/appartifact \
    -run '^(TestPublicImportObjectStoreRetryReuseAndPlacement|TestPublicImportObjectStoreCorruptionDoesNotPublish|TestUploadBlobReuseAcrossManifestsAndPublicImports|TestMinIOPlacementCopyReusesBlobsAndDeletes)$' >"$jobdir/delivery-artifact.jsonl" 2>&1
  go test -json -race -count=1 -timeout=3m ./pkg/appapi \
    -run '^TestPgPublicArtifactImportRoutesAndRunner$' >"$jobdir/delivery-api.jsonl" 2>&1
  go test -json -race -count=1 -timeout=3m ./pkg/directory/appdir \
    -run '^(TestPgArtifactImportDurableLeaseAndCancellation|TestPgFleetCopiesArtifactsBeforeTheFirstWorkerOnAPlacement)$' >"$jobdir/delivery-directory.jsonl" 2>&1
fi
if [ "$product" = 1 ]; then
  product_status=0
  go test -json -race -count=1 -timeout=5m ./pkg/appapi \
    -run '^(TestPgDevelopersMintAndRevokeOnlyShortTryAppKeys|TestPgRegistryPushCredentialAndOwnership|TestPgRegistryPushRefusedPastTheStorageCap|TestPgOrgAppDeleteRouteAndRepositoryRemoval|TestPgDeletedAppNameIsReusedAsANewIncarnation|TestPgNameReuseWaitsForTheDeleteToComplete|TestPgOrganizationSecretVersionsAreSealedThroughKMS)$' >"$jobdir/product-api.jsonl" 2>&1 || product_status=1
  go test -json -race -count=1 -timeout=3m ./pkg/directory/appdir \
    -run '^TestPgOrganizationArchiveWaitsForConfirmedCleanup$' >"$jobdir/product-archive.jsonl" 2>&1 || product_status=1
  go test -json -race -count=1 -timeout=3m ./pkg/appsecret ./pkg/workerlink \
    >"$jobdir/product-security.jsonl" 2>&1 || product_status=1
  (cd console && node_modules/.bin/vitest run src/lib/tryApp.test.ts --reporter=json --outputFile="$jobdir/product-console.json") \
    >"$jobdir/product-console.log" 2>&1 || product_status=1
  SEMA_TEST_DOCKER=1 go test -json -count=1 -timeout=10m ./cmd/sema-app \
    -run '^(TestQuickstartCommandsAreAllCovered|TestPgDockerQuickstartEndToEnd|TestDeploySelectsPublicSourceWithoutLocalWeights)$' >"$jobdir/product-cli.jsonl" 2>&1 || product_status=1
elif [ "$load" = 1 ]; then
  export SEMA_ADMISSION_HARNESS=1 SEMA_HARNESS_ENFORCE=1 SEMA_HARNESS_SCALE=1 SEMA_HARNESS_OUT="$jobdir"
  export SEMA_PLAN28_ROLLOUT_OUT="$jobdir/rollout-pins.json"
  go test -json -race -count=1 -timeout=2m ./pkg/directory/appdir \
    -run '^TestPgPreparedFleetKeepsOneWebSocketThroughPromotionAndRollback$' >"$jobdir/continuity.jsonl" 2>&1
  go test -json -race -count=1 -timeout=8m ./pkg/directory/appdir \
    -run '^(TestPgHarnessWaiterStorm|TestPgAdmissionLockStallIsAFastTypedRefusal|TestPgAdmissionBreakerRecoversAfterStatementStall|TestAdmissionBreakerOpensHalfOpensAndCloses)$' >"$jobdir/admission.jsonl" 2>&1
  go test -json -race -count=1 -timeout=3m ./pkg/appapi \
    -run '^TestPgLocalRolloutAndTrafficControls$' >"$jobdir/rollout.jsonl" 2>&1
  go test -json -race -count=1 ./pkg/gateway ./pkg/sessionclient ./pkg/appcontrol ./pkg/loadtest \
    >"$jobdir/refusals.jsonl" 2>&1
else
  # The broader migration check catches omissions from normal startup.
  go test -json -race -count=1 ./pkg/directory/appdir ./pkg/appapi ./pkg/appartifact ./pkg/agent ./cmd/sema-app \
  -run 'TestPgCapacityEvidence|TestCapacityEvidence|TestPgArtifactImport|TestPgPublicArtifactImport|TestPgArtifactCLIResumes|TestPgDeployUploadsWeights|TestRecycleInspection|TestContainerProfileArgs|TestVerifyContainerProfile|TestBaselineWait|TestCountComputeProcesses|TestGPUReplicaDefaults|TestICEPublicationArguments|TestEngineLaunchValidation|TestSupervisorRefuses|TestStartRecords|TestRestart|TestCancelledRestart|TestLeftoverComputeProcess|TestBaselineTolerance|TestPublicImport|TestArtifactRetention|TestUploadBlobReuse|TestLocalStore|TestArtifact(Source|ImportClient)|TestLoadExplicit|TestDeploy(Pinned|Builds|NoBuild|Explains|Uploads|Refusals|Stops|Shows|Timeout|Interrupt|Reports|Pins|Refuses|Selects)|TestDefault.*Migration' >"$jobdir/tests.jsonl" 2>&1
  go test -json -race -count=1 ./pkg/loadtest >"$jobdir/loadtests.jsonl" 2>&1
  infra/validation/.venv/bin/python -m pytest tools/tests/test_plan28_prepared_cleanup.py infra/localstack/tests/test_cost_inventory.py infra/localstack/tests/test_capacity_observations.py infra/localstack/tests/test_capacity_experiments.py infra/localstack/tests/test_economics.py infra/localstack/tests/test_load_budget.py infra/localstack/tests/test_plan28_campaign.py infra/localstack/tests/test_plan28_faults.py infra/localstack/tests/test_worker_kill_judgement.py infra/localstack/tests/test_plan28_rs01.py infra/localstack/tests/test_plan28_database.py -q >"$jobdir/capacity-python.log" 2>&1
fi
python3 -c 'import hashlib,json,pathlib,sys
before=json.loads(pathlib.Path(sys.argv[1]).read_text())
changed=[name for name,digest in before.items() if not pathlib.Path(name).is_file() or hashlib.sha256(pathlib.Path(name).read_bytes()).hexdigest()!=digest]
now={str(p) for base in ("pkg","cmd","apps/clients","infra/migrations") for p in pathlib.Path(base).rglob("*") if p.is_file() and p.suffix in (".go",".sql",".mjs",".html",".json")}
now.update(("tools/verify_public_import_jobs.sh","tools/plan28_prepared_cleanup.py","tools/tests/test_plan28_prepared_cleanup.py","infra/validation/rds_failover_evidence.py","infra/validation/tests/test_rds_failover_evidence.py","go.mod","go.sum","apps/examples/echo.json","apps/starters/websocket/image-proof.json"))
now.update(str(p) for p in pathlib.Path("infra/localstack").rglob("*") if p.is_file() and p.suffix in (".py",".json"))
if sys.argv[2]=="1":
    now.update(("docs/quickstart.md","tools/install.sh","console/package.json","console/package-lock.json","console/vite.config.ts","console/tsconfig.json"))
    for base in ("apps/starters","console/src","console/dev"):
        now.update(str(p) for p in pathlib.Path(base).rglob("*") if p.is_file() and not p.name.startswith("."))
changed.extend(sorted(now-set(before)))
if changed:
    print('"'"'Sources changed during verification; rerun for exact-diff qualification:'"'"',*changed,sep='"'"'\n'"'"')
    raise SystemExit(3)
print('"'"'Tested source identities remain unchanged.'"'"')
' "$jobdir/source-before.json" "$product"
if [ "$product" = 1 ]; then
  touch "$jobdir/product-source-verified"
  exit "$product_status"
fi
