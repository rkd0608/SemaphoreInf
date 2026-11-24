# Coding-agent continuation

The user authorized a fresh Codex chat when context becomes large, plus a portable handover for
Claude or another coding agent. This repository implements that workflow at Codex's native automatic
compaction boundary. It does not estimate tokens, poll chat logs, start a second paid CLI agent or
read raw transcripts. The current task is curated in
[`context/CONTINUATION_STATE.json`](context/CONTINUATION_STATE.json).

## Activation

The project hook file is [`.codex/hooks.json`](../.codex/hooks.json). **Automatic rollover requires
the user to review and trust these hooks once in Codex Settings → Hooks** (or `/hooks` in the CLI).
Installing the file and passing tests do not establish that trust or prove a live automatic rollover.
Existing sessions may need to resume/restart after activation. Do not change global trust records,
disable automatic approval review or claim activation merely because the file exists.

The desktop app's native `create_thread` tool must be available for automatic successor creation.
If it is unavailable, retain the packet and report that limitation; do not guess private sockets or
launch a substitute agent. CLI-only use can still prepare portable packets and transfer manually.

Codex documents [`PreCompact`, `SessionStart` and `PreToolUse` hooks](https://learn.chatgpt.com/docs/hooks).
`PreCompact` cannot launch a desktop chat directly. The harness saves a checkpoint before compaction;
`SessionStart` with source `compact` immediately supplies the model with the native dispatch protocol.
This is an event-driven agent workflow. Automatic context compaction is the rollover threshold.
An interrupted or failed turn can be recovered in an existing chat when the user asks to continue.

## What is preserved

`python3 tools/agent_harness.py prepare` writes a local, ignored packet under
`.agent-harness/handovers/<id>/`:

- `state.json`: curated objective, blocker, ordered next work, evidence hashes, exact Git HEAD/index,
  modified/untracked file hashes, environment paths, active-resource registry and compute reservations.
- `CODEX.md`: complete saved context and acquisition instructions for a new Codex chat.
- `CLAUDE.md`: the same portable context and acquisition instructions for another coding agent.

Packets contain file identities, not a backup of file contents. They require the same existing dirty
checkout and external pinned engine sources. A clean clone or new worktree would lose uncommitted work.
No environment values, auth files, transcript text or credentials are copied. Credential-pattern checks
are a final guard, not a substitute for reviewing curated state. Runtime files use private permissions.

Keep the curated task current after meaningful decisions, failures, tests and resource changes.
Evidence hashes must match. Before starting a long-running command/container/cloud job, record its
owner, identifier, deadline and cleanup command in `active_resources`, and set `safe_to_handoff` false.
The registry is maintained by the working agent; this harness does not discover all operating-system
or remote jobs. Clear it only after reconciling cleanup. No transfer dispatch is allowed while it is
nonempty or handover is unsafe. A handover does not renew compute authorization.

## Native automatic transfer

After trusted automatic compaction, the predecessor follows the injected instructions:

1. Atomically claim dispatch using the saved packet ID and its own `CODEX_THREAD_ID`:
   `python3 tools/agent_harness.py dispatch-claim --handover ID --session SOURCE_ID`.
2. Use `list_projects` to confirm the saved project. Call native `create_thread` **once**, using the
   returned short prompt and local-project target. The prompt points to the saved `CODEX.md`.
   Preserve the default model and the existing checkout.
3. Register the returned real thread ID:
   `python3 tools/agent_harness.py register --handover ID --session SOURCE_ID --successor NEW_THREAD_ID`.
4. Stop project work in the predecessor. Report the new chat and use `wait_threads` for progress.
5. The new chat claims before project reads or edits, using the literal command supplied by the
   `SessionStart` hook:
   `python3 tools/agent_harness.py claim --handover ID --session NEW_THREAD_ID --wait-seconds 30`.
   After claiming, read the saved packet and current curated state.

The child may start before registration; only repeat its claim while waiting. Do not edit project
files between preparing the packet and the successor's claim. Changed files, staged content, evidence,
task state or reservations invalidate the checkpoint. Existing files are never reset to make it pass.

Manual compaction prepares both packets without automatically dispatching a new chat. A deliberate
manual rollover may use the same native protocol above after preparing a packet. Automatic compaction
with live resources saves a packet but leaves cleanup in the current session.
If evidence has changed or checkpointing fails, native compaction can finish in the current writer
chat. Automatic dispatch still requires a valid checkpoint.

## Claude or another coding agent

Root [`CLAUDE.md`](../CLAUDE.md) provides startup instructions. To switch providers, the current writer
first updates the curated task and prepares a **fresh** packet, then releases it:

```sh
python3 tools/agent_harness.py prepare --session CURRENT_WRITER_ID
python3 tools/agent_harness.py release --handover ID --session CURRENT_WRITER_ID
```

When the user explicitly requests a manual transfer with cleanup still open,
mark each affected job `cleanup_only: true` after verifying that its runner
has exited. Use `release --carry-cleanup` with the fresh packet. The successor
claims the same checkout and inherits the unresolved cleanup records. Keep
`safe_to_handoff` false until cleanup is verified. Native automatic transfer
still requires settled resources.

Give the new agent the resulting absolute path to `CLAUDE.md` and the existing checkout. It must read
the packet, then claim using a distinct stable session identifier before editing:

```sh
python3 tools/agent_harness.py claim --handover ID --session ALTERNATE_SESSION_ID --agent claude
```

`--agent claude` is the manual alternate-agent route and can be used by another coding tool. It does
not launch Claude, transfer credentials or make Codex hooks run in that other tool. Do not start the
alternate agent until the previous writer has released and stopped. Releasing an older stale packet
does not repair it; prepare a fresh one while still owning the checkout. A released manual
packet can also be claimed by Codex with the default `--agent codex`.

## Duplicate protection and recovery

File locking serializes dispatch and writer ownership. Repeated preparation of an unchanged task is
idempotent. Each dispatch has one native launch opportunity. The trusted `PreToolUse` hook records
launch admission before the native call. Report unknown results, errors and queued `clientThreadId`
values and reconcile the launch before taking further action. Register only a confirmed real `threadId`.

A former writer can regain ownership by claiming a valid transfer. The hook allows that current
writer to use the checkout even when its previous outgoing transfer is recorded as claimed.
Preparing the next transfer gives it a fresh packet ID even when the checkout is unchanged.
The earlier packet remains on disk for reference.

When the user asks to continue in an existing Codex chat after an abrupt stop, use the trusted
recovery path from that chat:

1. Run `python3 tools/agent_harness.py status` to identify the recorded writer and unresolved jobs.
2. Call native `wait_threads` with the recorded writer as the sole target and `timeoutMs: 0`.
   The `PostToolUse` hook checks that the local writer is idle and its latest turn was interrupted
   or failed. The observation is tied to the requesting chat and expires after 60 seconds or on
   the old writer's next project tool call.
3. Follow the hook's literal `recover-current` command, then read the current curated state and
   continue in the same checkout. The coordinator marks the outgoing packet abandoned if it is
   still prepared or dispatch was claimed and the launch marker is explicitly false. It fences
   the previous writer under the same lock that guards launch admission. An admitted launch, a
   missing launch marker during dispatch, or an unclaimed registered successor requires
   reconciliation before recovery.

Local test wrappers can settle their registrations after confirming cleanup. Register the run with
`"kind": "local"` and a unique job ID. In the same wrapper, after verifying that its processes and
containers stopped, run `python3 tools/agent_harness.py settle-local --job JOB_ID --session WRITER_ID`.
Run the cleanup and settlement on test failure too. This records a durable receipt for that exact
registration before updating the curated task. Recovery can recognize a completed job even if the
chat stopped before the registry rewrite or an old packet still references the job. The wrapper
should leave the job registered if it cannot verify cleanup. The harness never infers cleanup from
an elapsed deadline or a chat's status.

If Codex did not report a terminal turn state, or the recovery hook is unavailable, an operator can
transfer ownership from a terminal outside the locked chat. Check the owner's native chat status
and verify jobs against their actual processes or provider state. If cleanup of an older job is
confirmed, remove only its entry from `docs/context/CONTINUATION_STATE.json` and set
`safe_to_handoff` when all resources are settled. Keep historical packets and coordinator records.
Use the confirmed real chat IDs and verify the resulting owner.

```sh
python3 tools/agent_harness.py recover --expected-owner "$stopped_chat_id" \
  --successor "$existing_chat_id" --confirm-stopped
python3 tools/agent_harness.py status
```

Recovery refuses a changed owner, an unresolved native launch, or an unsettled job.

Trusted `PreToolUse` hooks deny engineering calls by retired/competing writers and allow only the
literal coordinator commands and native transfer/status calls needed to finish transfer. They are a
cooperative guard: not all tools necessarily emit hooks, hook infrastructure can fail open, and
non-Codex agents do not inherit these hooks. All agents must also honor the ownership protocol.

The initial local tests cover dirty/untracked preservation, evidence/budget/index staleness, ignored
transcripts, credential refusal, unsafe jobs, repeated/concurrent dispatch, delayed registration,
single-writer transfer, repeated generations and explicit alternate-provider release. Run:

```sh
make test-agent-harness
ruff check tools/agent_harness.py tools/tests/test_agent_harness.py
```

These tests simulate native hook payloads and thread registration without opening extra chats or
spending on hardware. The new recovery `PostToolUse` hook requires review and trust in Codex
Settings → Hooks. Local tests do not establish app trust or live rollover.
On 2026-11-06, all **20 handover tests** and all **167 validation tests** passed; the affected Python
lint/format checks and repository diff whitespace check also passed.
On 2026-11-12, the operator recovered a stopped owner after confirming the recorded local test job
had shut down. The in-chat recovery regression tests cover native observation binding, stale and
active owner refusal, dispatch fencing and local cleanup receipts. The short native prompt and
recovery after a dispatch claim that stopped before launch are covered by simulated hook tests.

## Current engineering handover

The [integrated local exact-worker proof](verification/local-runtime-secrets.md) passed CORE-02's
local gate with a pinned image, prepared artifact, dummy secret, and durable startup reports.
Use the current curated state and the next prerequisite-ready item in the blueprint. The context
index retains historical GPU evidence and authorization boundaries.

## Recovery diagnostics (2026-11-22)

The guard accepts literal coordinator commands through `Bash`, `exec_command`, and
`functions.exec_command`. While locked, `printenv CODEX_THREAD_ID` is also allowed;
`status` returns `requesting_session`. Use that native ID literally in a claim.
Shell substitutions and arbitrary environment reads remain refused.

A stale checkout, budget or evidence is a terminal claim failure, not a registration
wait. Only a registration/ownership refusal is retried during `--wait-seconds`.
Never reset changed files or rewrite an immutable packet to force a claim through.

If an operator has confirmed the previous writer released ownership, the owner is
`null`, no launch is pending and resources are settled, the operator can explicitly
recover the existing checkout despite stale packet files:

```sh
python3 tools/agent_harness.py recover --expected-owner none --successor NATIVE_THREAD_ID --confirm-stopped
```

This checks the owner under lock and retains resource and pending-launch refusals.
It does not authorize cloud spending. Refresh changed evidence hashes in the curated
state after reviewing the changes. If ownership is non-null, use its exact recorded ID
and the stopped-writer recovery procedure above.

During the 2026-11-22 incident the user removed the harness PreToolUse registration
from `.codex/hooks.json`. It remains disabled pending explicit reactivation and trust;
unit tests do not prove live app hook compatibility. Agents must still follow the
single-writer protocol.

A writer recovered explicitly from owner=null after releasing its own packet can
prepare a fresh packet once it owns the checkout again. The prior released packet
is retained immutable. This recovered-release path is covered by the 2026-11-23
regression; 46 harness tests pass locally. No hook trust setting was changed.
