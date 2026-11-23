---
description: Classify a failed run or test as product, harness, packet or cloud
agent: plan
---

Read the artifacts in $ARGUMENTS. If the argument is empty, ask which run or test failed.

For every failed check, read the full record before summarizing it. Then classify it with one
label:

- `product`: the platform did the wrong thing.
- `harness`: the test, oracle, generator or capacity input is wrong.
- `packet`: the frozen inputs or topology are invalid.
- `cloud`: the provider genuinely refused or failed, with the provider's own evidence.
- `unverified`: the retained evidence does not establish the cause.

For each finding give the exact file, check name and the few lines that matter. Do not infer
a cloud cause from a product symptom. Propose the smallest follow-up for each, and say which
one is the real blocker.

Do not edit files. Do not start a run.
