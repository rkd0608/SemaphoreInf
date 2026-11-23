---
description: Update curated state and prepare a handover packet
agent: writer
---

Prepare a clean handover, do not launch a successor.

1. Confirm `active_resources` is empty and `safe_to_handoff` is true in
   `docs/context/CONTINUATION_STATE.json`. If not, stop and report what is still running.
2. Update the curated state: current task, decisions, failures, evidence hashes, open
   risks, next step. Keep it concise.
3. Update the queue items and plan notes touched in this session.
4. Run:

   ```sh
   python3 tools/agent_harness.py prepare --session "$OPENCODE_SESSION_ID"
   ```

5. Verify the packet it prints:

   ```sh
   python3 tools/agent_harness.py verify --handover <packet-id>
   ```

6. Report the packet id, directory, hash checks and the exact claim command for a successor.

Do not release, claim for another session, or create a chat unless the user explicitly asks.
