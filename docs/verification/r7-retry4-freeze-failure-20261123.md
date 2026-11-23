# R7 retry4: local capacity validation failure

Date: 2026-11-23. Diagnosis only; no implementation change or paid retry.

The operator's traceback identifies a deterministic packet/validation mismatch,
superseding the handover's unverified transient-discovery hypothesis.
`dist/r7-session-20261123-retry4/run_full_r7.py:135` supplies
`service_type="m5.xlarge"`. `infra/validation/staging_capacity.py:7` lists only
`t2.small`, `t2.medium`, `t3.small`, `t3.medium`, `t3.large`, and `t3.xlarge`.
Its service/relay/builder membership check at line 44 rejects `m5.xlarge`.
The relay and builder both select supported `t2.small`.

`staging_freeze.freeze()` calls `resolve()` at line 45 before its first cloud
command. An offline reproduction extracted the exact capacity keyword arguments
from the launcher's AST and reproduced the same `ValueError` in both `resolve()`
and `freeze()`. A cloud stub that raises on every call recorded **zero calls**.
No credentials or provider access were needed for this reproduction.

```python
from staging_capacity import resolve

resolve(
    window="w1", standard_vcpus=32, gateway_count=2,
    service_type="m5.xlarge", relay_type="t2.small",
    builder_type="t2.small", worker_type="t2.small",
    worker_count=1, nebius_gpu=True,
)
# ValueError: unsupported CPU type for a staging service, relay or builder
```

The launcher, capacity resolver and freezer SHA-256 values match their entries
in retry4's `image-plan.json`. This is an internally inconsistent frozen packet,
not source drift. Repeating the unchanged launcher will reproduce the failure.

Why preparation missed it: the launcher's `--check` branch validates bake pins,
release provenance and artifact hashes, then returns before calling
`freeze_run()` or `resolve()`. The existing R7 capacity test exercises the
default service type, not the launcher's explicit `m5.xlarge` topology.
The full workflow performs the bake before checking this topology.

## Outcome and boundaries

Read whole: `dist/r7-session-20261123-retry4/bake/result.json`.
It records `status="pass"`, `environment="real GPU"`,
`preflight.passed=true`, matching host/container GPU UUIDs, and
`cleanup.verified_empty=true`, with every temporary-resource list empty and
`errors=[]`. The retained image is `computeimage-e00w6ne605nmhcha4m`.
These are bake/preflight results, not R7 workload qualification or a fresh
provider inventory check.

Locally, neither `plan-r7.json` nor `run-r7/` exists in retry4. The exception
precedes the suite approval/claim and subprocess launch. The reservation ledger
contains only retry4's $5 bake entry; total reservations are $444.309999,
not verified billed spend. No new reservation was added during diagnosis.

The separately authorized correction should align the intended service topology
with the capacity contract and exercise the exact launcher options before any
paid stage. Preserve the successful bake evidence and inspect immutable pin and
authorization implications before preparing a continuation. No correction,
packet rewrite, cloud call, watcher restart, commit or push was performed here.
