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

Codex documents [`PreCompact` and `SessionStart` hooks](https://learn.chatgpt.com/docs/hooks).
`PreCompact` cannot launch a desktop chat directly. The harness saves a checkpoint before compaction;
`SessionStart` with source `compact` immediately supplies the model with the native dispatch protocol.
This is an event-driven agent workflow. Automatic context compaction is the rollover threshold.

**There is no writer ownership or lock** (removed 2026-12-16 at the user's request). Any number of
Codex, Claude or other sessions may work in this checkout at the same time. Nothing claims,
releases or recovers the checkout, and no hook blocks a tool. Sessions coordinate the ordinary way:
check `git status` before editing files another session may be changing, and stage and commit only
your own files.

## What is preserved

`python3 tools/agent_harness.py prepare` writes a local, ignored packet under
`.agent-harness/handovers/<id>/`:

- `state.json`: curated objective, blocker, ordered next work, evidence hashes, exact Git HEAD/index,
  modified/untracked file hashes, environment paths, active-resource registry and compute reservations.
- `CODEX.md`: complete saved context and start instructions for a new Codex chat.
- `CLAUDE.md`: the same portable context and start instructions for another coding agent.

Packets contain file identities, not a backup of file contents. They require the same existing dirty
checkout and external pinned engine sources. A clean clone or new worktree would lose uncommitted work.
No environment values, auth files, transcript text or credentials are copied. Credential-pattern checks
are a final guard, not a substitute for reviewing curated state. Runtime files use private permissions.

Keep the curated task current after meaningful decisions, failures, tests and resource changes.
Evidence hashes must match. Before starting a long-running command/container/cloud job, record its
owner, identifier, deadline and cleanup command in `active_resources`, and set `safe_to_handoff` false.
The registry is maintained by the working agent; this harness does not discover all operating-system
or remote jobs. Clear it only after reconciling cleanup. No automatic dispatch is allowed while it is
nonempty or handover is unsafe. A handover does not renew compute authorization.

## Native automatic transfer

After trusted automatic compaction, the predecessor follows the injected instructions:

1. Claim the single launch for the saved packet, using its own `CODEX_THREAD_ID`:
   `python3 tools/agent_harness.py dispatch-claim --handover ID --session SOURCE_ID`.
   This guards against opening two chats for one packet; it does not lock the checkout.
2. Use `list_projects` to confirm the saved project. Call native `create_thread` **once**, using the
   returned short prompt and local-project target. The prompt points to the saved `CODEX.md`.
   Preserve the default model and the existing checkout.
3. Stop project work in the predecessor and report the new chat.
4. The new chat reads the saved packet and current curated state, then continues. No claim is needed.

Report unknown results, errors and queued `clientThreadId` values; never retry the launch.
Changed files, staged content, evidence, task state or reservations invalidate a checkpoint for
automatic dispatch. Existing files are never reset to make it pass.

Manual compaction prepares both packets without automatically dispatching a new chat. Automatic
compaction with live resources saves a packet but leaves cleanup in the current session. If evidence
has changed or checkpointing fails, native compaction finishes in the current chat.

## Claude or another coding agent

Root [`CLAUDE.md`](../CLAUDE.md) provides startup instructions. To hand context to another agent,
update the curated task and prepare a packet, then give the agent the packet's `CLAUDE.md` path:

```sh
python3 tools/agent_harness.py prepare --session YOUR_SESSION_ID
```

Any session may prepare a packet. An unchanged task reuses its packet ID. The newest packet is
recorded in `.agent-harness/latest.json` and shown by `python3 tools/agent_harness.py status`.

## Local job cleanup

Register a local test run with `"kind": "local"`, a unique job ID and `"owner"` set to the session
that started it. In the same wrapper, after verifying that its processes and containers stopped, run
`python3 tools/agent_harness.py settle-local --job JOB_ID --session THAT_SESSION_ID`. Run cleanup
and settlement on test failure too. This records a durable receipt for that exact registration
before updating the curated task. Leave the job registered if cleanup cannot be verified; the
harness never infers cleanup from an elapsed deadline or a chat's status. `status` lists jobs that
are still unsettled, in the curated state or the newest packet.

## Tests

```sh
make test-agent-harness
ruff check tools/agent_harness.py tools/tests/test_agent_harness.py
```

The tests simulate native hook payloads without opening chats or spending on hardware. They cover
dirty/untracked preservation, evidence/budget/index staleness, ignored transcripts, credential
refusal, unsafe jobs, single-launch dispatch, overlapping sessions, that no hook ever blocks a tool,
removal of old ownership records, and local cleanup receipts. Local tests do not establish Codex app
hook trust or a live rollover.

## History

Until 2026-12-16 the harness enforced one writer per checkout: sessions claimed, released and
recovered ownership, and a `PreToolUse` hook denied tools to other sessions. The user removed that
rule. Old `owner`, `transfers` and `recoveries` records in `.agent-harness/control.json` are dropped
the next time the harness writes it. Historical packets stay on disk for reference.

## Current engineering handover

The [integrated local exact-worker proof](verification/local-runtime-secrets.md) passed CORE-02's
local gate with a pinned image, prepared artifact, dummy secret, and durable startup reports.
Use the current curated state and the next prerequisite-ready item in the blueprint. The context
index retains historical GPU evidence and authorization boundaries.
