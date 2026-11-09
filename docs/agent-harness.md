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
This is an event-driven agent workflow, not an independently running service. Automatic context
compaction is the supported threshold; there is no configurable percentage/token monitor here.

## What is preserved

`python3 tools/agent_harness.py prepare` writes a local, ignored packet under
`.agent-harness/handovers/<id>/`:

- `state.json`: curated objective, blocker, ordered next work, evidence hashes, exact Git HEAD/index,
  modified/untracked file hashes, environment paths, active-resource registry and compute reservations.
- `CODEX.md`: complete start prompt for a new Codex chat.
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
   returned prompt and local-project target. Preserve the default model and the existing checkout.
3. Register the returned real thread ID:
   `python3 tools/agent_harness.py register --handover ID --session SOURCE_ID --successor NEW_THREAD_ID`.
4. Stop project work in the predecessor. Report the new chat and use `wait_threads` for progress.
5. The new chat claims before engineering work:
   `python3 tools/agent_harness.py claim --handover ID --session NEW_THREAD_ID --wait-seconds 30`.

The child may start before registration; only repeat its claim while waiting. Do not edit project
files between preparing the packet and the successor's claim. Changed files, staged content, evidence,
task state or reservations invalidate the checkpoint. Existing files are never reset to make it pass.

Manual compaction prepares both packets without automatically dispatching a new chat. A deliberate
manual rollover may use the same native protocol above after preparing a packet. Automatic compaction
with live resources saves a packet but leaves cleanup in the current session.

## Claude or another coding agent

Root [`CLAUDE.md`](../CLAUDE.md) provides startup instructions. To switch providers, the current writer
first updates the curated task and prepares a **fresh** packet, then releases it:

```sh
python3 tools/agent_harness.py prepare --session CURRENT_WRITER_ID
python3 tools/agent_harness.py release --handover ID --session CURRENT_WRITER_ID
```

Give the new agent the resulting absolute path to `CLAUDE.md` and the existing checkout. It must read
the packet, then claim using a distinct stable session identifier before editing:

```sh
python3 tools/agent_harness.py claim --handover ID --session ALTERNATE_SESSION_ID --agent claude
```

`--agent claude` is the manual alternate-agent route and can be used by another coding tool. It does
not launch Claude, transfer credentials or make Codex hooks run in that other tool. Do not start the
alternate agent until the previous writer has released and stopped. Releasing an older stale packet
does not repair it; prepare a fresh one while still owning the checkout.

## Duplicate protection and recovery

File locking serializes dispatch and writer ownership. Repeated preparation of an unchanged task is
idempotent. Each dispatch has one native launch opportunity. Unknown results, errors and queued
`clientThreadId` values must be reported rather than retried automatically. Only a confirmed real
`threadId` can be registered. Inspect `python3 tools/agent_harness.py status` and reconcile the actual
native chat before any manual recovery; do not delete coordinator state to force a second writer.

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
spending on hardware. They do not prove the user's hook trust state or live automatic compaction.
On 2026-11-06, all **20 handover tests** and all **167 validation tests** passed; the affected Python
lint/format checks and repository diff whitespace check also passed.

## Current engineering handover

Latest full-model hardware was **H100 80GB**, not L4. Read the
[retained H100 result](verification/settlement-binding-retest-20261106.md) and curated task for exact
pins and report hashes. It produced audio and paused, then failed at the initial grouped worker
readiness check before settlement/capture/resume. The next bounded step is read-only diagnostics for
that guard's four conditions, preserving all denials and owner state. Full Wave-2 recovery and
qualification remain open; new GPU work is not authorized by a context handover.
