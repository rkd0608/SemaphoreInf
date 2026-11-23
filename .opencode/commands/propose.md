---
description: Propose the next three tasks without editing the queue
agent: proposer
subagent: true
---

Read `docs/context/CONTINUATION_STATE.json`, `docs/agent-queue.md`, the active plan and the
most recent verification reports. Return exactly three proposals in the format of
`docs/agent-proposals.md`.

For each: title, why now, acceptance, scope, risk, approval and effort. Prefer work that
closes an observed selected-path failure or an accepted qualification gate. Do not duplicate
a queue item. Do not edit files or add anything to the queue.
