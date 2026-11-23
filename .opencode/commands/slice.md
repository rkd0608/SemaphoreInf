---
description: Implement one approved queue item, tests first
agent: writer
---

Implement queue item $ARGUMENTS.

If the argument is empty, use the first item in `docs/agent-queue.md` with `status: queued`
and `approval: none`.

Follow `docs/agent-writer-contract.md` exactly:

1. Quote the acceptance, scope and expected files.
2. Write the failing test and show the failure.
3. Make the smallest change that passes.
4. Run `/verify` and report every command and exit code.
5. Launch `/review`, fix blocking findings, re-run the gates.
6. Update the queue, plan note, `docs/context/CONTINUATION_STATE.json` and the evidence
   report.
7. Commit once. Do not push unless the user approves or runs `/ship`.

Stop and ask if the acceptance is ambiguous, the task needs a protected path or a paid run,
a gate fails twice, or the diff grows beyond the expected files.
