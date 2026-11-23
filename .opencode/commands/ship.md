---
description: Verify, review, commit and push one accepted slice
agent: writer
---

Ship the current slice only if it is already green.

1. Run `/verify`. Every command must pass; `SKIPPED` is not a pass.
2. Run `/review`. Address every blocking finding and re-run `/verify`.
3. Confirm the diff matches the queue item's expected files. If it grew, stop and explain.
4. Confirm no credential, `.env` file, root `sema-app` binary or unrelated working-tree
   change is staged.
5. Update the queue item's `status`, `evidence` and `result`; update the plan note and
   `docs/context/CONTINUATION_STATE.json`; add or update the evidence report.
6. Make exactly one commit:

   ```
   <type>: <description>

   <why, one short paragraph>

   Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
   ```

7. Push with `git push origin HEAD:main` and `git push origin HEAD`. Never force.

If any gate fails, stop and report. Do not amend, rebase, force or skip hooks.
