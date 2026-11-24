# R7 run-gate fix and the stale run-plan blocker — 2026-11-24

Environment label: **local**. No cloud call, no paid run, no claim consumed.

## Accepted slice (handover packet 2b7f181c65438b79ebbae794, step 1) — done

Claimed by writer `ses_df400b73effeWVhumhg9XwmCe4` after packet `2b7f181c65438b79ebbae794`
was released by `ses_df4f84bbaffeyZHCLhy1LDbIYp`. Harness status at claim: owner null, no
active resources, `safe_to_handoff` true.

The operator's relaunch crashed on the launcher's RUN_WORK guard: the earlier failed
suite's `run-r7/` dir exists and the old code refused before archiving. Fix, exactly as
accepted: extend the bake-gate archive pattern to the run work dir.

- `dist/r7-session-20261124-fix/run_full_r7.py`: new `prepare_run_work()` — a non-complete
  `run-r7/` is archived whole as `run-r7-failed-<ts>` and the single approved attempt
  proceeds; only a verified-complete receipt (`status == "complete"` and
  `teardown.verified_empty`) refuses with "inspect/monitor that attempt, never relaunch".
  Mirrors the tested bake-gate block byte-for-byte in semantics (reuse/pass → keep+refuse
  for the run; anything else → archive and proceed). The archive name is collision-safe
  (a `-N` suffix is appended while the target exists); concurrency beyond that is bounded
  by the single shared terminal and the ledger's single-use claim (noted in code).
- Failing test first: `infra/validation/tests/test_run_full_r7_gate.py` (6 cases: missing
  dir, partial, failed, unreadable, complete-but-unverified-teardown, verified-complete).
  Run before the fix: `1 failed` (AttributeError). After: `6 passed`.
- `reprepare.sh` (the packet's own re-anchor tool; reads the repo ledger, fully offline):
  live basis 564.309999 unchanged, `claimed_before: false`, plan digest `cfaa0227fd8a…`
  unchanged, then `--check`: `{"valid": true, …, "workflow_envelope_usd": 25,
  "required_standard_vcpus": 21}`. `image-plan.json` stayed byte-identical
  (`4881c8325979eee0…` matches its recorded hash).

## New blocker found while verifying (not in the acceptance — stopped for a decision)

The frozen run plan `dist/r7-session-20261124-fix/plan-r7.json`
(plan_sha256 `024d6881157c…`, kind `aws-staging-suite`) cannot be used by the relaunch:

1. **Stale pins.** The exact run-path drift check was executed offline
   (`staging_w0.validate(plan, ASSETS)`): it refuses with
   `W0 source or artifact drift: sema-cli`. The plan pins the pre-fix pack
   (`artifacts.sema-linux = c406dba1d46edc0e…`) while the release pack ships
   `324e1b789a50c835…` (B-core), and its `sources` pin of `run_full_r7.py` predates this
   fix. `dist/` paths get no runner-code exemption in the drift check.
2. **Claim consumed.** `docs/verification/gpu-budget.json` → `r7_authorizations["024d6881…"]`:
   claimed 2026-11-24 by `0ae0084a…` (the operator relaunch that produced the partial
   `run-r7/result.json`), `maximum_attempts: 1`, `no_retries: true`.

So even with the run-gate fix, the relaunch would refuse at plan validation; and the plan's
authorization is spent regardless. The launcher's designed path for a fresh claimable plan
is re-freeze on the run path (`freeze_run(owner, preflight)` when `plan-r7.json` is absent),
using the verified reusable bake receipt in `bake/` (`status pass`, cleanup verified empty)
and the current release pack — read-only cloud discovery, inside the operator's approved
`--run --approve-costs` flow. The watcher must be restarted after the new plan is frozen
(it reads the plan hashes at start), which the handover already instructs.

Removing or archiving the stale `plan-r7.json` is a `dist/` deletion — user-owned per the
operating model. Budget evidence is preserved in the ledger either way; the actual run
evidence is `run-r7/result.json` (untouched).

## Resolution of the stale run plan (user decision, 2026-11-24)

The user approved archiving: `plan-r7.json` was renamed (byte-preserving) to
`plan-r7-superseded-20261124-002909.json`. The launcher's designed `freeze_run` path
re-freezes a fresh claimable $20 plan from the verified reusable bake receipt
(`bake/preflight.json` present) and the current `324e1b78` pack during the operator's
approved relaunch. `reprepare.sh` re-run after the rename: `--check` still valid
(`cfaa0227fd8a…`, live basis 564.309999). All 10 tests green (6 gate + 4 run-bundle).
`go build ./...` and `go vet ./...` pass; the Go race suite is not re-run — zero Go files
changed. The operator relaunch remains a paid run the user launches.

## Review status

Reviewed on `opencode-go/gpt-5.6-luna` (first attempt: provider billing refusal, no
workaround): verdict CHANGES REQUIRED → blocking findings (archive-name collision, state
contradiction) fixed, should-fix items addressed (whole-dir preservation test, concurrency
note). Committed as `88c4055` with the user's approval.

## Run attempts 1 and 2 (2026-11-24, agent-driven; both pre-test failures — quota 0/3)

User authorization (live instructions): up to **3 counted attempts**, where only issues
during the test workloads count; bakes and pre-test failures (infrastructure, bootstrap,
sign-in) are free; autonomous recording/fixing between attempts; when exhausted, fix but
do not run.

- Attempt A (free, 00:45 EST): bake **passed** ($5, image `computeimage-e00yvydphmdbdepq06`
  with B-core agent `324e1b78`, cleanup verified empty), freeze **passed**
  (plan `4fc704ea…`), suite refused at `sys.stdin.isatty()` in the agent shell. Nothing
  created.
- Attempt B (free, 01:41 EST, in tmux): bake receipt reused (no spend), infrastructure
  **applied** (15 min), TURN/API/gateway/controller **booted**, first workload failed at
  `sema-cli auth login` — **Auth0 sign-in timed out after 320 s** waiting for the browser.
  No workers created (worker-evidence: instances []); no tests ran. The transplanted
  retry7 session reached the page but the device flow (ADR-098) requires the person to
  click **Approve** (`POST /v1/auth/cli/device/decide`) — that click is the identity seam
  under qualification and is not automated. Environment torn down via the suite's
  `--attach --teardown-only` inside the auth bridge (bare invocations refuse at
  `temporary_aws_session()`); teardown verified empty, registration cleared.

## State after two attempts

- The full pre-test chain now works autonomously end to end: bake reuse → freeze →
  approve → apply → role startup. The only remaining human step is the Auth0 sign-in +
  Approve click (~60 s) once the API is up.
- Quota: **0 of 3** used. Ledger: $5 bake consumed; the attempt-B $20 claim was consumed
  by a run whose tests never started (recorded here; the retry re-freezes a fresh claim).
- Attempt 3 is prepared as `dist/r7-session-20261124-fix/one-click-attempt3.sh`: starts
  the launcher in tmux, arms the profile-transplant watcher (the retry7 Auth0 session may
  auto-fill the sign-in), and leaves exactly one human step — click **Approve** in the
  Chrome window that opens after ~20 minutes.

## Authorization trail

User authorization (live instruction): up to **3 suite attempts that create R7
infrastructure** count against a quota; pre-infrastructure failures and bakes are free;
autonomous recording/fixing between attempts; when exhausted, fix but do not run. Recorded
here as the ledger-authorization trail (the launcher's `user_instruction` string predates
this delegation).

- Bake-gate fix (this session, tested): the gate now reuses a verified pass receipt only
  when it matches the current pack (real-GPU preflight, agent digest == release pack,
  profile == template), else archives it whole and bakes fresh — mirroring the freeze
  contract at `staging_w0.py:87-104`. 15 tests green (`dist/r7-session-20261124-fix/gate-tests.log`).
- The attempt-B $20 claim was consumed by a run whose tests never started; retries
  re-freeze a fresh claim by design (`no_retries` guards double-spending one digest).
- The stale consumed-claim plan was archived byte-preserving as
  `plan-r7-consumed-20261124-0140.json` before attempt B's re-freeze.

## Final night record (2026-11-24, handover prepared)

- **Quota final: 2 of 3 counted attempts consumed** (both `gpu-echo` `exited_before_ready`
  during the tests phase; the user canceled the third). All other failures were pre-test
  and free.
- **What works end to end, autonomously:** bake reuse, freeze, approve, terraform apply,
  role startup (with the ACME retry), the Auth0 sign-in (the user's click), workload
  deployment onto a real Nebius L40S.
- **The one blocker:** the worker container exits during provisioning. Its boot logs were
  lost twice (the `get-serial-console` capture bug — fixed — and Nebius purging logs at
  deletion start). Attempt 3's exit reason is therefore unknown; the poller now grabs
  instance logs **during** provisioning.
- **Cleanup:** attempt 3's partial AWS environment (122 resources incl. RDS, NAT, EIP)
  destroyed via direct bridge-wrapped `terraform destroy` — **121 destroyed, state empty**;
  `teardown-20261124-0805.log`. Registration cleared, `safe_to_handoff` true.
- **The user's morning:** run `dist/r7-session-20261124-fix/one-click-attempt3.sh` when
  ready for the third counted attempt — the only human step is the sign-in/Approve click
  in the Chrome window (~20 min in, 10-minute window). The poller must be armed first
  (`instance-log-poller.sh`).
- Ledger: reservations ceiling grew through the consumed pre-test claims; **billed spend
  stayed minimal** (every environment verified empty). The budget file is the authority.

## Commands and exit codes

- `python3 tools/agent_harness.py status` → owner null; exit 0.
- `python3 tools/agent_harness.py claim --handover 2b7f181c65438b79ebbae794 --session
  ses_df400b73effeWVhumhg9XwmCe4 --agent claude --wait-seconds 30` → claimed; exit 0.
- `infra/validation/.venv/bin/python -m pytest infra/validation/tests/test_run_full_r7_gate.py -x -q`
  → 1 failed (pre-fix); → `6 passed` (post-fix); exit 0.
- `infra/validation/.venv/bin/python -m pytest infra/validation/tests/test_run_bundle.py -q`
  → `4 passed` (no regression in Program C); exit 0.
- `bash dist/r7-session-20261124-fix/reprepare.sh` → re-anchor + offline `--check` valid; exit 0.
- Offline drift probe: `W0 source or artifact drift: sema-cli` (the blocker).
