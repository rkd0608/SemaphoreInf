# Agent operating model

Active from 2026-11-22. Loaded into every OpenCode session through
`.opencode/opencode.jsonc`. This is the contract for autonomous work, not a plan.

The short version: **agents own bounded, verifiable slices; the user owns judgment,
approvals and risk.**

## 1. Roles

| Role | May do | May not do |
|---|---|---|
| `writer` (primary) | Edit the checkout, run local tests, commit after the gates; push only with approval | Start a paid cloud/GPU run, change acceptance, touch protected paths without approval |
| `writer-fast` (primary) | The same, for small low-risk items only | Take a task that touches state machines, billing, auth, placement, migrations or more than ~5 files |
| `reviewer` (subagent) | Read the diff, tests and evidence; run read-only inspection | Edit anything, approve its own work |
| `verifier` (subagent) | Run the project gates and report exact results | Fix anything |
| `proposer` (subagent) | Read state, queue, plans and evidence; return three proposals | Edit files or add queue items |
| `explore` / `general` (built-in subagents) | Read-only search and research | Edit anything |
| user | Product decisions, approvals, paid runs, secrets, acceptance changes, deletions | Delegate final judgment to an agent |

Only one writer may own the checkout. `writer-fast` is a different primary agent, not a
second concurrent writer.

## 2. Ownership

1. Run `python3 tools/agent_harness.py status` before editing.
2. If the owner is not your session, stop. Do not edit, do not "just prepare" files, do not
   create a worktree or a second chat.
3. Do not create worktrees, switch branches or copy the checkout unless the user asks.
4. A subagent never edits. It reports to the parent session.

The harness is the source of truth for ownership. If it disagrees with a document, the
harness wins.

## 3. Work source

The only source of approved work is [`docs/agent-queue.md`](agent-queue.md).

- Start the first item with `status: queued` and `approval: none`.
- `approval: human` means: prepare the smallest patch or exact commands, then stop for
  approval. Do not apply a cloud, security or migration change.
- `approval: paid-run` means: prepare the frozen packet and stop. The user launches it.
- `status: blocked` means: do not start it; work the blocker named in the item.
- If no item is eligible, do not invent work. Run `/propose` and stop.
- An agent may change only `status`, `evidence` and `result` lines in the queue. It may
  never edit `acceptance`, `scope`, `approval`, `risk`, or add/remove items.

Proposals go to [`docs/agent-proposals.md`](agent-proposals.md), never directly into the
queue.

## 4. Approval matrix

| Action | Policy |
|---|---|
| Read, search, glob, grep, web research | auto |
| Build, vet, unit/race tests, local stack tests, lint | auto |
| Edit non-protected code, tests, docs | auto |
| New test or fixture that proves an approved acceptance | auto |
| Edit an existing migration, Terraform, worker image, CI, hooks, harness | **ask** |
| Add a dependency, change `go.mod` / `go.sum` | **ask** |
| New migration | **ask** |
| Edit `AGENTS.md`, `CLAUDE.md`, `.opencode/**`, `docs/adr/**` | **ask** |
| Commit locally | auto after `/verify` is green and `reviewer` approves |
| Push to `main` | **ask**; the user runs `/ship` or explicitly approves. Never force. |
| Force push, history rewrite, `git reset --hard`, `git clean -f`, `rm -rf` | **never** |
| `aws *`, `nebius *`, `terraform apply/destroy/import/state *` | **never by an agent**; prepare and ask |
| Paid AWS/Nebius/GPU run, image bake, deleting real resources | **user only**, with fresh explicit approval |
| Secrets, tokens, keys | never in files or chat; process environment only |
| Delete run evidence under `dist/` or `docs/verification/` | **user only** |
| Change an acceptance test, threshold or gate | **user only** |

`ask` means use the `question` tool and wait. A denied tool is not a suggestion to find a
workaround.

## 5. Per-slice loop

1. **Select** one queue item; quote its acceptance, scope and expected files.
2. **Reproduce** with a failing test, or with the exact command/artifact that will prove it.
3. **Change** the smallest amount that passes. No drive-by refactors.
4. **Verify** with `/verify`. Exact commands and exit codes.
5. **Review** with `/review` (different model, read-only).
6. **Fix** blocking findings, then re-run the gates.
7. **Record** queue status, plan note, `CONTINUATION_STATE.json`, evidence report.
8. **Commit** one slice locally. **Push** only when the user approves or runs `/ship`.
9. **Propose** one next task. Do not add it to the queue.

A slice that cannot finish in one session is not a slice. Split it or stop at a clean
boundary.

## 6. Definition of done

A slice is done only when all of these are true:

- the acceptance test failed before the change and passes after it, or the acceptance is a
  command/artifact and its output is attached;
- the relevant gates are green, with the commands and exit codes in the report;
- the diff matches the item's expected files; anything else is called out;
- no unrelated file, generated binary or credential is staged;
- the queue item has `status: done` and an evidence path;
- the plan note and `docs/context/CONTINUATION_STATE.json` are current;
- the evidence report under `docs/verification/` names the environment honestly
  (local, simulated, staging or real GPU);
- one commit exists with the project trailer;
- no active resource or long-running job is left behind.

Test/owner counts are not completion. A green unit test is not staging evidence.

## 7. Stop and ask

Stop before the next action when:

- the acceptance is ambiguous, contradictory or not executable;
- the task needs a protected path, a new dependency, a migration or a cloud write;
- the same gate fails twice for the same reason;
- the diff grows beyond the item's expected files;
- a test, threshold or fixture would need weakening;
- evidence contradicts the curated state or an older verification report;
- another writer owns the checkout;
- the task needs credentials, a paid run, deleting data or deleting real resources.

"I can probably make it pass" is not a reason to continue. Ask.

## 8. Evidence rules

- Label every result: **local**, **simulated**, **staging** or **real GPU/production**.
- A local or simulated pass never qualifies a staging or GPU gate.
- Cite the exact artifact path and check name. Do not summarize a result you did not read.
- A newer specific result supersedes an older status summary. Say which one you used.
- Keep `dist/` run evidence. Add a new run; never rewrite an old result.
- When a referenced evidence file changes, update its hash in
  `docs/context/CONTINUATION_STATE.json`.
- Report failures as one of: product defect, harness/oracle defect, config/packet defect,
  or real cloud refusal. Do not blur them.

## 9. Cloud and paid-run rules

- No paid AWS, Nebius or GPU run without fresh explicit user approval for that run.
- The agent prepares: frozen plan, packet hash, estimated cost, resources, teardown, and
  the exact launch command. The user launches.
- Credentials stay in the process environment. Never write them to a file, a handover, a
  prompt, a commit or chat.
- Any created resource is registered in `CONTINUATION_STATE.json` before the run, with id,
  owner, deadline and cleanup. `safe_to_handoff` stays false until cleanup is verified.
- A run is not complete until teardown is verified empty for that run's scope.
- Read-only cloud queries through MCP are allowed but still need approval. Shell `aws` and
  `nebius` are denied by default.

## 10. Long-running local jobs

Before starting anything that outlives a normal tool call:

1. Add it to `active_resources` in `docs/context/CONTINUATION_STATE.json`.
2. Set `safe_to_handoff` to false.
3. Record the job id, owner session, deadline and cleanup command.
4. After cleanup is verified, settle it and set `safe_to_handoff` back to true.

A 2-hour soak, a local stack suite, a Docker build or a browser run counts.

## 11. Prompt and context hygiene

- Start a fresh session per slice. Read the curated state first; do not carry a giant old
  transcript.
- Do not paste whole logs. Cite the path and the few lines that matter.
- Do not trust a summary over the diff and the test output.
- If the state docs are stale, fix them in the same slice or stop and say so.
- Keep the root `sema-app` binary out of commits. Build to a scratch path.

## 12. Failure taxonomy

Every failed check gets one label:

| Label | Meaning | Owner |
|---|---|---|
| `product` | The platform did the wrong thing | writer + reviewer |
| `harness` | The test, oracle or generator is wrong | writer |
| `packet` | The frozen inputs/topology are invalid | user + writer |
| `cloud` | The provider genuinely refused or failed | user, with evidence |
| `unverified` | The evidence does not establish the cause | next investigator |

Do not turn a `harness` or `packet` failure into a product fix, and do not call a `cloud`
refusal a product bug.

## 13. Related documents

- [Writer contract](agent-writer-contract.md)
- [Approved queue](agent-queue.md)
- [Proposals](agent-proposals.md)
- [Continuation state](context/CONTINUATION_STATE.json)
- [Harness runbook](agent-harness.md)
- [AGENTS.md](../AGENTS.md)
