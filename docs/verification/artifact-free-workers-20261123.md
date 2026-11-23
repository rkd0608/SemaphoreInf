# Artifact-free workers and local HTTP streaming, 2026-11-23

Environment: **real local CPU/Docker/PostgreSQL**; provider launch tests use recorded/fake
responses. No cloud allocation, GPU run, Terraform plan/apply, commit or push.

## Contract and implementation

The container image supplies runtime/code and can also contain all application assets.
Optional artifacts supply separate, revision-pinned files such as weights/configuration.
Their manifest records paths, sizes and SHA-256 digests; preparation and worker-side
verification protect exact file identity before the worker serves. Secrets use their own
delivery path and are not artifacts.

A frozen spec with `Artifacts == nil` now explicitly requires no bundle:

- Revision resolution still validates the spec digest, resolved image and app identity.
  Allocation skips the operator preparation-row check only for that absent manifest;
  existing artifact-backed revisions retain the check. The allocation stores SQL `NULL`
  for an absent digest; no synthetic manifest/hash or dummy files are used.
- Worker enrollment resolves the same frozen revision and compares its spec/artifact
  identity. Worker delivery returns no grants for the artifact-free branch. Bootstrap
  verifies the exact spec digest, app name, absence of grants and absence of a manifest
  digest, then records the existing joined-worker verification receipt. It does not
  download, materialize or mount a bundle.
- The existing verification/readiness checks against the live joined epoch remain.
  A new epoch clears verification. This change does not add a new proof-origin or
  hardware-attestation contract beyond the existing worker credential protocol.
- EC2 and Nebius launchers accept an absent artifact digest only when the parsed frozen
  spec has no manifest; presence mismatches fail before provider creation.

No migration, new dependency or ADR was needed. Artifact-preparation enrollment still
refuses an artifact-free revision; the workload harness skips that unnecessary request.

## Additional observed local failures corrected

The now-runnable worker exposed gaps the component tests had missed:

1. Streaming load created an empty HTTP transport, discarding the configured private CA.
   It now clones the configured transport while retaining its header deadline and
   redirect refusal. A real loopback TLS regression failed before and passes afterward.
2. The harness truncated usage bounds to seconds. A subsecond workload collapsed into an
   invalid empty window; it now preserves microseconds. The regression failed before.
3. Local Caddy had no streaming gateway route. It now forwards the root `/stream` and
   deeper paths; organization/API routes retain their API classification.
4. The load URL omitted the actual app path and sent `/` upstream. It now appends the
   path from the frozen fixture spec after the platform `/stream` prefix.
5. A run could report `complete` with zero successful sessions because only usage and
   cleanup were checked; even a recorded failed check did not fail workload status.
   HTTP now requires six successful sessions, each with at least two received body reads.
   Any false recorded workload check now fails the workload before `complete` is assigned.
   Read counts describe client observations, not guaranteed wire-chunk boundaries.

The earlier R7 image-reference correction also changed the shared echo example and broke
existing digest/image tests. The exact shared example was restored. Qualification of
`docker.io/library/python@...` now happens only in the R7 fixture pack, preserving both
the original example digest and the CLI-compatible R7 reference.

## Real local results

Historical results are retained without rewriting their status. Raw observations supersede
the two false-positive completion summaries below.

| Run | Actual result |
|---|---|
| [20261123-1421-ed21](../../dist/localstack/runs/20261123-1421-ed21/result.json) | Steady 30/30 sessions and clean usage; rollout and tenant workloads complete. HTTP failed because of the old client TLS behavior, then usage-window truncation. Teardown verified empty. |
| [20261123-1431-4082](../../dist/localstack/runs/20261123-1431-4082/result.json) | **Not a streaming pass** despite `complete`: 0/6 successful, 404/connect errors; the edge route was missing. Teardown verified empty. |
| [20261123-1433-be4e](../../dist/localstack/runs/20261123-1433-be4e/result.json) | **Not a streaming pass** despite `complete`: 6 admitted but all `no_media`; the fixture returned a nonmatching answer at `/`. The output check was false but status handling had not yet enforced it. Teardown verified empty. |
| [20261123-1436-676b](../../dist/localstack/runs/20261123-1436-676b/result.json) | **HTTP streaming pass:** 6/6 `ok`, each with 12 body reads, 6 matched usage rows, `usage.clean: true`; all six checks pass, including zero open sessions/held slots/duplicate live resources. Teardown verified empty. |

These are selected local workflow proofs across runs, not one all-green run of the entire
platform/fault matrix or native GPU R7. CUDA/device behavior, L40S memory recycling,
model inference and provider networking remain real-hardware qualification work.

## Proposer-reviewed staging routing

The user requested a proposer review before the protected Terraform edit. The proposer
rejected the initial patch that mixed four path evaluations and six wildcards into the
WebRTC rule: AWS documents limits of three evaluations per condition and five wildcards
per rule. [Official ALB condition documentation](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/rule-condition-types.html).

The user explicitly approved the revised source-only patch: a declarative map preserves
WebSocket/WebRTC resource keys/priorities 10/11 and adds `http_stream` at priority 12.
Each rule has two path patterns and three wildcards, forwarding to the same public gateway.
HTTP root/deep paths are routed without rewriting or model-specific edge policy. Gateway
admission, tenant checks, pinning and usage remain authoritative. Proposer and reviewer
confirmed the applied source; deployed ALB behavior remains unverified.

## Verification commands

All commands below exited 0 after the corrections:

- `go build ./...`
- `go vet ./...`
- `SEMA_TEST_PG='postgres://sema@127.0.0.1:55439/sema?sslmode=disable' go test -race -count=1 ./...`
  against a disposable loopback-only PostgreSQL container. Optional external-service tests
  remain gated; this is not a claim that skipped Docker/MinIO/ClickHouse/browser tests ran.
- `/private/tmp/sema-r6-tools/golangci-lint run --new-from-rev=HEAD ./...`
- `/private/tmp/sema-r6-tools/golangci-lint fmt --diff`
- `infra/validation/.venv/bin/python -m pytest infra/localstack/tests infra/validation/tests/test_r7_pack.py infra/validation/tests/test_stream_edge_contract.py -q`
  — 117 passed.
- `ruff check` / `ruff format --check` on changed Python files and `git diff --check`.
- `terraform fmt -check infra/terraform/staging/edge.tf`
- `terraform -chdir=infra/terraform/staging validate` — configuration valid. The first
  sandboxed schema-plugin launch failed; offline validation with loopback/plugin access passed.
- `tools/with-test-identity.sh python3 infra/localstack/stack.py run --workload steady-reuse,http-stream,rollout,tenants`
  — partial run 1421 above, exit 1; passed workloads retained as scoped evidence.
- `tools/with-test-identity.sh python3 infra/localstack/stack.py run --workload http-stream`
  — final run 1436 above, exit 0 after observed fixes.

New database regression covers allocation, SQL NULL absence, worker join, refusal before
verification, wrong manifest refusal, successful current-epoch claim and refusal after
rejoin clears verification. Worker-client tests reject wrong spec identity, invented
manifest digest and unexpected grants without invoking a local artifact store. Provider
tests cover both absent and present manifests and reject mismatches before create.

Read-only reviews found no blocker in the optional-manifest implementation, streaming
transport, path/oracle corrections, or final staging route map. Test PostgreSQL and all
local stacks were removed after completion. Existing unrelated dirty work remains intact.
Fresh artifacts/source pins and explicit plan-bound approval remain required before a
paid staging/GPU run; historical R7 packets must not be reused.
