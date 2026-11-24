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

## Run attempt 1 (2026-11-24, agent-driven at the user's instruction)

User authorization (live instruction): up to **3 suite attempts that create R7
infrastructure** count against a quota; pre-infrastructure failures and bakes are free;
autonomous recording/fixing between attempts; when exhausted, fix but do not run. Recorded
here as the ledger-authorization trail (the launcher's `user_instruction` string predates
this delegation).

- Bake-gate fix (this session, tested): the gate now reuses a verified pass receipt only
  when it matches the current pack (real-GPU preflight, agent digest == release pack,
  profile == template), else archives it whole and bakes fresh — mirroring the freeze
  contract at `staging_w0.py:87-104`. 15 tests green (`dist/r7-session-20261124-fix/gate-tests.log`).
- Run attempt A (free): the operator's relaunch died in `freeze` — the stored receipt was
  the pre-fix pack (`c406dba1`), correctly refused. Diagnosed, fixed.
- Run attempt B (free): agent-run 00:45 EST — bake **passed** ($5 claim consumed, new
  image `computeimage-e00yvydphmdbdepq06` with B-core, cleanup verified empty), freeze
  **passed** (plan `4fc704ea…`), suite refused at `sys.stdin.isatty()` (agent shell is not
  a terminal; Auth0 identity flow needs the operator). Nothing created; quota NOT consumed.
- Plan `4fc704ea` is authorized but `claimed_by: None` — the next launcher run re-approves
  it without a re-freeze; ledger basis 569.309999 matches.
- Remaining: the user runs the launcher in their own terminal (Auth0 in Chrome + masked
  prompts), then infrastructure starts → suite attempt 1 of 3.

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
