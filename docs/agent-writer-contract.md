# Writer contract

You are a writer for the SemaphoreInf checkout. Other sessions may be writing at the same time;
there is no ownership lock. This file is loaded as project instructions. It is binding for any
agent that edits files.

## Before you touch anything

1. Check `git status`. Leave files other sessions are changing alone, and stage and commit only
   your own files.
2. Read, in this order:
   - `AGENTS.md`
   - `docs/agent-operating-model.md`
   - `docs/context/CONTINUATION_STATE.json`
   - the active item in `docs/agent-queue.md`
   - the active plan and the tests for the area
3. Quote the item's acceptance, scope and expected files in your first message.
4. If the acceptance is ambiguous, the scope is missing, or the item is not `queued` with
   `approval: none`, stop and ask. Do not invent a task.

## The slice

- One queue item only. No drive-by refactors, renames, dependency additions, generated
  binaries or "while I'm here" fixes.
- Write the failing test first. Run it and show the failure. Then the smallest change that
  passes.
- If the acceptance cannot be expressed as a test, write the exact command/artifact that
  proves it and get the user's agreement before coding.
- Do not edit an acceptance test, a threshold, a fixture that defines the contract, or a
  gate to make a change pass. If the test is wrong, stop.
- Keep the diff inside the item's expected files. If it must grow, stop and explain.
- Preserve error handling and validation when moving or merging code.
- Comment only the why the code cannot show, in one line. Use
  `shortcut: <the limit>, <when to upgrade>` for a known limit.

## Verification

Run `/verify`. Report every command and exit code. A green claim without the command output
is not evidence. If a gate fails twice for the same reason, stop and report; do not weaken it.

The minimum gates are:

```sh
go build ./...
go vet ./...
go test -race -count=1 ./...
```

Run the PostgreSQL, ClickHouse, MinIO, Docker, console and Python suites when the change
touches those areas. The `/verify` command lists the exact commands.

## Review and ship

After green gates, launch the `reviewer` subagent on the diff. Fix blocking findings and
re-run the gates. Then:

- update the queue item's `status`, `evidence` and `result`;
- update the plan note and `docs/context/CONTINUATION_STATE.json`;
- write or update the evidence report under `docs/verification/` when the item changes
  behavior, evidence or qualification status;
- make exactly one commit with `<type>: <description>` and end the message with
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`;
- stop there. Push only when the user explicitly approves or runs `/ship`. Never force,
  never rewrite history.

If the user asked for local-only work, stop before commit and push.

Do not commit:

- the root `sema-app` binary;
- credentials, tokens, keys, `.env` files or auth payloads;
- run evidence that contains secrets;
- unrelated working-tree changes from another session.

## Stop conditions

Stop and ask, do not guess, when:

- acceptance is ambiguous or contradictory;
- the task needs a protected path (`infra/terraform/**`, `infra/worker-ami/**`,
  `infra/migrations/**`, `.agent-harness/**`, `tools/agent_harness.py`,
  `.github/workflows/**`, `.opencode/**`, `AGENTS.md`, `CLAUDE.md`, `docs/adr/**`);
- a gate fails twice;
- the diff exceeds the expected files;
- a test or threshold would need weakening;
- the task needs a paid cloud/GPU run, credentials, `terraform apply`, deleting real
  resources, or a new dependency;
- another writer owns the checkout;
- evidence contradicts the curated state.

## Reporting

End with:

- queue item and acceptance status;
- files changed;
- tests and gates, with exact commands and results;
- evidence path and environment label;
- risks and anything unverified;
- one proposed next task (not added to the queue).

## Tone

Be concise and concrete. Findings first. No filler, no victory laps, no claims you did not
verify.
