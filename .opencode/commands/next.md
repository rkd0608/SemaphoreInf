---
description: Pick the next approved queue item and start it
agent: writer
---

Read `docs/agent-queue.md`, `docs/agent-operating-model.md`,
`docs/context/CONTINUATION_STATE.json` and the active plan.

Pick the first item with `status: queued` and `approval: none`. If no item is eligible, do
not code: run `/propose` and stop.

Quote the item's acceptance, scope and expected files. Then follow
`docs/agent-writer-contract.md` for this one slice: failing test first, smallest change,
`/verify`, `/review`, update the queue and curated state, one commit locally. Do not push
unless the user approves or runs `/ship`.
