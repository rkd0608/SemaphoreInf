# S3 Moshi launcher and CPU rehearsal — 2026-11-08

The launcher is built and the shared proof job passes on local CPU processes. No Modal build,
provider allocation, GPU run, approval claim or allowance change occurred. This is preparation,
not the second-stack proof or outsider onboarding. S3 remains active.

## Implementation

- `infra/validation/s3_run.py` defaults to producing an offline proposal. It reconstructs
  `git archive --format=tar e6a55d2722a65870ef52a6c9f6ecfc0e90f38362 moshi`, verifies SHA256
  `6fc179efae1044036e3bd67705cd43b172e4d7d588751c6f02ea93acc603af44`, and uploads only that
  archive's `moshi/` context plus the explicitly listed harness files and binary.
- `Image.from_dockerfile` uses the unmodified upstream Dockerfile. Separate harness layers
  install Postgres and add the executable, two migrations and three probe/job files. The outer
  sandbox starts `sleep infinity`; the contained agent owns the original model command.
  Both sandbox and model working directories are `/app`. The harness uses `uv run` with a
  separate WebSocket client dependency; no model source or app command is patched.
- `infra/validation/s3_job.py` starts an isolated loopback Postgres, migrates, starts the API,
  creates a disposable tenant, deploys through the API, binds the container receipt to the
  deployed spec, then starts the contained agent and durable gateway. CPU mode exchanges exact
  opaque text/binary messages. GPU mode uses the Moshi Opus duplex probe twice. Each close must
  produce a fresh ready generation before proceeding. Two usage records, session generations
  `1,2`, app retirement, no open sessions and actual model listener closure are required.
- The outer CLI requires a fresh, matching, unclaimed ledger authorization, sufficient allowance,
  an owner, and test credentials in `MODAL_TOKEN_ID` / `MODAL_TOKEN_SECRET` **process environment
  only**. It uses the existing atomic claim/settlement functions; the old standing instruction
  cannot launch this campaign by itself. Credentials are not uploaded or saved. Platform and
  provider variables are excluded from the child process environment.
- Allocation intent is registered before cloud work. Sandbox creation is attempted once. An
  ambiguous result triggers tag-based read-only reconciliation and termination of discovered
  owned containers, but leaves the intent unsafe for manual reconciliation. Status is checked
  before termination; cleanup must return a terminal receipt before intent can be cleared.
  Registry or cleanup failure makes the result fail. Inner process exit and outer container
  termination are separate checks.

## Actual CPU evidence

[Retained result](s3-launcher-cpu-20261108.json): real native `sema-app` processes and real isolated
Postgres on this Mac; echo deployed via API and supervised without Docker. Echo's spec changes
only `max_replicas=1` (contained mode) and its local interpreter path. Two exact text/binary
sessions passed on generations 1 and 2; generation 3 became ready; exactly two usage rows were
written; deletion retired the model and closed its listener. All owned platform processes and
Postgres stopped. The native and Linux amd64 executables both build.

The same `s3_job.py` is used remotely. This rehearsal does **not** prove the Debian package layer,
remote image build, CUDA, Moshi dependencies/weights, remote cleanup or duplex GPU output.
Outer allocation/lifecycle behavior is fake-tested. No actual CPU Modal job was run.

Focused verification: 29 launcher/duplex/existing campaign checks passed initially; the launcher
suite now passes 7 checks after the post-claim budget correction below. The initial checks pass, including the fake that
answers only after input stops being rejected as duplex. Python lint/format pass for new files.
The exact Modal image recipe constructs locally with installed SDK 1.6.3; provider methods have
not been executed. An existing unrelated trailing blank line in `wave2-scope-control.md` remains.
Early local invocation errors (argument-name mismatch and restricted loopback binding) were
corrected before the successful rehearsal; no provider request occurred.

## Reviewable GPU proposal (not authorized)

[Offline proposal](s3-moshi-plan-20261108.json) binds the Linux amd64 binary, source files,
Moshi spec, pinned context and passing CPU evidence. It selects exactly one `H100!:1` gVisor
sandbox, a 3,600-second sandbox lifetime, no retry, and a **$10 estimated compute reservation**.
At the ledger's conservative $7/GPU-hour plus $3/CPU-hour this covers the one-hour sandbox;
image-build billing and provider actual billed spend are not measured or a hard dollar cap.
Current cumulative reservations: **$192.809999**; proposed total: **$202.809999**. No ledger
entry, allowance raise or authorization has been added.

Moshi's upstream base, dependencies and model resolution remain unpinned. This run pins build
inputs, not a reproducible registry image or weights. Cold startup and two subsequent model
loads may exhaust the bounded lifetime; that is a failed attempt, not a reason to retry or weaken
acceptance. Runtime versions and image-build success remain real-run observations.

Offline preparation after building the binary:

```sh
GOOS=linux GOARCH=amd64 go build -o /tmp/sema-s3-amd64 ./cmd/sema-app
python3 -m infra.validation.s3_run --binary /tmp/sema-s3-amd64 \
  --source-repo /tmp/sema-s3-moshi-source \
  --output docs/verification/s3-moshi-plan-20261108.json
```

Only after fresh user approval: record the single-use plan-digest authorization and allowance
raise in the ledger, obtain process-only test credentials, then invoke the launcher with `--run`,
`--plan`, `--authorization`, `--budget-usd` and a **new** output filename. Revalidate sources first.
Do not reuse earlier Qwen/MiniCPM-o authorization. After any failed run report before fixing; the
plan-12 stop rule still applies. Outsider onboarding remains a separate outstanding S3 proof.

## Follow-up local correction, 2026-11-08

Readiness review found that the first launcher would recalculate `prior_reserved_usd` after
claiming its own reservation and reject the approved proposal before allocation. Validation now
excludes only the exact reservation ID with the matching plan digest and amount. An unrelated
reservation, wrong plan, missing claim or any other changed budget still refuses. A regression
checks those cases. Seven launcher checks and lint/format pass; the shared in-container job and
its CPU evidence are unchanged. The offline proposal has been refreshed; no authorization,
allowance, reservation or provider allocation changed. Process-only test credentials are absent
from this session's environment. Explicit approval of the reviewed GPU proposal remains pending.

## Subsequent GPU attempt and CPU correction, 2026-11-08

The no-run/pending-approval statements above describe preparation only. The subsequently approved
single attempt is now consumed: [run-1 result](s3-moshi-result-20261108.md). It built and reached
app readiness on H100, then failed with `AttributeError` at the first session probe. No completed
session or duplex proof. Inner cleanup and outer termination (independently exit 137) are confirmed.
The real sphn API mismatch was reproduced and fixed locally; 11 focused CPU checks pass. The SDK
app ID field in the ambiguity path was also corrected from an observed read-only SDK error.
The original proposal remains historical; [proposal b](s3-moshi-plan-20261108b.json) is a new,
unclaimed proposal pinned to the corrected code and real codec proof. No GPU rerun has started.
Reservations now total $202.809999. Fresh approval is required for attempt 2; stop if it fails.

## Subsequent corrected attempt — PASS, 2026-11-08

[Moshi attempt 2](s3-moshi-result-20261108b.md) passed both duplex sessions, automatic restart
and GPU-baseline guards, exactly two usage records and inner/outer cleanup. Independent terminal
poll returned exit 137. It consumes the final approved attempt; no further run is authorized.
Cumulative reserved compute is $212.809999, not billed spend. S3 remains active solely for the
independent outsider quickstart proof; S4 has not started. This supersedes pending-rerun statements
above, while preserving the original failure and preparation evidence.
