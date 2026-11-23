# R7 failure diagnosis and local-first checks, 2026-11-23

**Later evidence:** the [artifact-free worker/streaming report](artifact-free-workers-20261123.md)
supersedes the open worker-lifecycle and selected local-serving blockers below. It also
records the correction to the image fix: the shared echo example is restored exactly;
only the R7 pack qualifies its Docker Hub reference. Local steady/rollout/tenant checks
and the final HTTP 6/6 check passed across runs; native GPU R7 remains unqualified.

Environment: **local**, with actual public registry metadata and a real local Docker stack.
No cloud allocation, GPU run, new budget authorization, commit or push in this session.

## Immediate failure

The immutable [run 4 result](../../dist/r7-session-20261122/run-r7-d/result.json) reports
`sema-cli image exited 1` as the primary error. Its app-status 404 is collected afterward
by failure-evidence capture. `allocations: []` is consistent with failure before deployment.
The forwarded API/controller files contain port-forward notices, not application journals.

The exact frozen CLI at `dist/r7-assets-20261122-d/sema-cli`, given the frozen GPU echo
reference `python@sha256:cce12316475d7d56d605f76e1d811d0dc4e7227f2d4afd29951521264f504ff8`,
exits 1 immediately with `--image must be a registry reference pinned by a SHA-256 manifest
digest`. It does so before network access. `Run.deploy` creates the organization before
publication, but publication precedes artifact upload and app deployment. This establishes
a deterministic packet defect; the captured 404 does **not** establish an organization/auth defect.
The old runner dropped the image command's stderr, hiding the decisive message.

## Correction and prevention

- Qualify the echo fixture as `docker.io/library/python@` with the **same** digest.
- Preserve the bounded image-publication CLI diagnostic. Other command output remains
  suppressed because it may contain issued credentials.
- `StagingTarget.up` now runs `image_preflight` before infrastructure creation. The frozen
  CLI validates every remote fixture spec and imports its exact registry image proof.
- Retain successful image proofs by pinned reference and reuse them during deployment;
  do not repeat that registry dependency after infrastructure creation.
- `staging_suite.py --image-preflight --plan PLAN --artifacts ASSETS --work NEW_DIR
  --workload r7` runs the same gate without sign-in, cloud identity, a paid claim or
  infrastructure creation. Ordinary invocation without `--run` remains offline validation.
  This mode needs registry network access; it reads manifest/config documents, not image layers.

Historical frozen packets remain unchanged. They still contain the bad reference and old
source pins. The next staging run requires a fresh packet and explicit plan-bound approval.

## Verification

The new reference, diagnostic and preflight tests failed before implementation. The proof-reuse
test also failed before its correction. Sandbox loopback denial was an environment limitation;
the same tests ran with local loopback access.

| Command/check | Exit | Result |
|---|---|---|
| Exact frozen CLI import with shorthand reference | 1 | Reproduced immediate validation failure |
| Same CLI import with qualified reference and empty Docker configuration | 0 | Exact Linux/amd64 proof collected |
| `StagingRun.preflight_images()` using that frozen CLI and source-generated corrected R7 specs | 0 | All three specs and public image imports pass; [result](../../dist/r7-local-preflight-20261123/result.json) |
| `infra/validation/.venv/bin/python -m pytest infra/validation/tests infra/localstack/tests -q` | 0 | 599 passed, 7 skipped before the final cache/command-isolation additions |
| `infra/validation/.venv/bin/python -m pytest infra/validation/tests/test_r7_pack.py infra/validation/tests/test_staging_w0.py infra/localstack/tests/test_staging_target.py -q` | 0 | Final changed-area suite: 50 passed, 1 skipped |
| `python3 infra/localstack/stack.py check` | 0 | Real local services, TLS edge/API reachability and metrics pass; [result](../../dist/localstack/runs/20261123-1354-5688/result.json); teardown verified empty |
| `ruff check` and `ruff format --check` on the six affected Python files; `git diff --check` | 0 | Pass |

The local startup check uses a placeholder identity configuration. It does not sign a customer
in, deploy a workload, generate media, or qualify GPU-01..04. Public registry verification
is real network evidence, not proof that a remote worker can pull layers or execute them.
The Go CLI binary was unchanged; the local stack rebuilt the current Go application successfully.
No new claim about PostgreSQL-backed customer-journey tests or the full Go race suite is made.
Independent read-only review found proof re-fetch after preflight; this was fixed and reviewed
again with no blocker.

## Order before another full run

1. Exercise the customer journey on the local stack: sign-in/create organization, publish,
   upload, deploy/prepare, readiness, session, streaming, recycle, usage and cleanup. Existing
   entry point: `python3 infra/localstack/stack.py run --workload
   steady-reuse,http-stream,rollout,tenants`. It requires interactive test-identity sign-in.
   The interactive HTTP-streaming rehearsal remains open; startup success cannot replace it.
2. Exercise the selected R7 orchestration with a simulated provider/device boundary and keep
   every simulated GPU result labelled. The real CLI, API, database, gateway and artifact
   handling should remain in this path. The existing judgment simulations alone are not a
   complete packet-to-session rehearsal.
3. Freeze the corrected exact packet only after local gates settle. Run offline validation
   and its `--image-preflight` before requesting a paid attempt.
4. Under fresh approval, use a bounded GPU/provider canary for the remaining real boundaries:
   remote boot/enrollment, layer pull, CUDA/device access, gateway route and a session/recycle.
   Then execute the full selected R7 scenarios with the same qualified pins and verified teardown.

A CPU-only Mac can rehearse the platform workflow and injected failures. It cannot qualify
NVIDIA driver/CUDA behavior, L40S memory return, actual model output, or real provider networking.
These are separate evidence boundaries, not reasons to discover ordinary packet defects on
paid infrastructure. Do not weaken GPU checks or use blind retries to claim completion.

## Interactive rehearsal attempt (2026-11-23, 14:06 UTC)

User-approved local suite `steady-reuse,http-stream,rollout,tenants` signed in successfully
as run `20261123-1406-8f6f`. Result: **partial, no serving qualification**.
API logs establish the artifact-upload cause: S3 PutObject returned HTTP 507 with
`XMinioStorageFull`, surfaced to the CLI as HTTP 503. Host free disk was about 4.5 GiB.
No disk threshold was lowered, and no evidence or model pack was deleted.

The artifact-free HTTP-stream fixture independently failed with preparation HTTP 409;
its runtime status was `preparation: not_required`. `Run.deploy` unconditionally enrolled
artifact preparation despite skipping upload for an artifact-free spec. Corrected to
prepare only when an artifact was uploaded. The regression test's preparation stub now
raises if invoked for that fixture: failed before the change;
`infra/validation/.venv/bin/python -m pytest infra/localstack/tests/test_gpu_workers.py -q`
passes 5 tests afterward. Affected Python lint/format checks pass. Read-only review found
no blocker. This correction still needs a real journey rerun.

[Actual result](../../dist/localstack/runs/20261123-1406-8f6f/result.json) records verified
empty teardown for processes, containers, volumes and networks. The earlier attempt
`20261123-1400-49b8` stopped at uncompleted sign-in and also cleaned up.

Continuation is blocked on local disk headroom. Read-only inspection found ~8.3 GiB in
`~/Library/Caches/go-build` and ~17 GiB in `~/.cache/uv`. Clearing those regenerable
caches outside the checkout was proposed to the user; **not executed**. No paid run.

## Rerun after approved cache cleanup (2026-11-23, 14:10 UTC)

User authorized clearing Go and uv caches. `go clean -cache -testcache` exited 0,
freeing about 8 GiB and raising free space to about 13 GiB. `uv cache clean` waited
on shared locks held by running connector processes; it was interrupted (exit130),
without forcing cleanup or stopping connectors. The uv cache remains intact.

Run `20261123-1410-71e4` signed in, published the exact image, uploaded/prepared the
artifact, launched workers and completed **30/30 steady sessions**, with 30 matched usage
rows and `usage.clean: true`. This is real local CPU serving evidence.

The artifact-free HTTP-stream fixture passed deployment after the harness fix but
remained `warming`, with no allocations, `preparation: not_required` and
`readiness: waiting_for_replica`. Source confirms `artifactRevision` rejects nil
Artifacts; allocation, worker delivery and materialization still assume a bundle.
This is a product lifecycle gap, beyond the first harness preparation409.
No dummy artifact or gate weakening was introduced.

The run was interrupted after diagnosis instead of waiting for the600-second readiness
timeout. HTTP streaming, rollout and tenant-isolation serving are **not qualified** by
this run. [Result](../../dist/localstack/runs/20261123-1410-71e4/result.json) records
verified empty teardown; no local processes/containers/volumes/networks remain.
The selected R7 GPU fixtures all declare artifacts, but this broader local platform
rehearsal does not yet pass. Full GPU R7 remains unexecuted on this Mac.
