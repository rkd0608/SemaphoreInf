# SemaphoreInf coding-agent entry point

Read `AGENTS.md`, `docs/context/CONTINUATION_STATE.json` and
`docs/agent-harness.md` before substantial work. This file does not replace those instructions.

The current checkpoint uses the existing dirty local checkout and external pinned engine sources.
Do not start from Git HEAD alone or create a clean worktree; that would omit substantial work.
Latest hardware was H100 80GB, not L4. Its initial worker-readiness refusal remains unresolved.

For a supplied handover packet, read its `CLAUDE.md` and `state.json`. Before modifying files,
run `python3 tools/agent_harness.py status` and acquire its writer role using the packet's command.
A Claude/manual takeover requires the current Codex writer to prepare a fresh packet and release
ownership first. Do not force a concurrent takeover or start another Codex chat from Claude.

Update the curated continuation state after meaningful evidence/decisions and before handing off.
Register active jobs/resources before starting them and resolve cleanup before transfer. Preserve
failed reports, exact pins and conservative budget reservations. A handover carries no credentials,
new compute authorization or qualification claim. Never copy raw old chat transcripts into prompts.
