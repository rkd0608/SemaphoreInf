# Plan 28 local campaign dispatcher and prepared CPU rehearsal

2026-11-30 ET. The dispatcher validated all 13 campaign cases and ran the
prepared CPU adapter from a Codex command with approved access to Docker Desktop,
PostgreSQL IPC and loopback. The default sandbox policy remains in place.

| Campaign case | Observed local result |
| --- | --- |
| `P28-DELIVERY` | The versioned MinIO object probe passed and the compiled worker used prepared content. |
| `P28-SESSION` | One granted WebSocket Echo session served through the durable gateway. |
| `P28-RECYCLE` | The settled session retained generation 1 and epoch 4. The same replica reached generation 2. |
| `P28-CAPACITY` | One unambiguous readiness-before-request join. Full warm eligibility remains unknown and `warm_hit_rate` is null. |

The report keeps nine cases blocked locally and all 13 hosted verdicts blocked.
The prepared fixture ran on one local CPU allocation. The capacity matrix,
hosted security and fault cases, real-model soak and all-in costs remain open.

Run `Oi7Qo3` exited zero. All 804 input source hashes matched at completion.
The versioned MinIO probe, compiled Docker fixture, 98 selected Go checks,
56 loadtest checks and 118 selected Python checks passed. The loadtest suite
skipped the optional external Echo case. The broader local Python and harness
suite passed 392 tests, including the 11 dispatcher regressions, when run with
approved loopback binding. The default sandbox returned `Operation not permitted`
for staging fixtures that bind localhost.

The wrapper checked one allocation and one worker PID. No matching container,
network or volume remained, PostgreSQL and MinIO stopped and the harness settled
the registered local job.

The retained report is `/private/tmp/p28-01a22cb3/campaign-report.json`, SHA-256
`4d847e46d3fb251611ad2d7cc63b759e55601651e7488408a0af27a44f046d00`.
It records the tested draft digest and hashes for the runtime pins, source
inventory, collector and cleanup receipts under
`/private/tmp/p28-01a22cb3/sema-public-import-verification.Oi7Qo3`.

## Reproduction

Run the draft validation with the repository Python environment:

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py
```

For the prepared CPU gate, supply a new private results directory with enough
scratch space and access to the local PostgreSQL and MinIO binaries and the
cached Docker image. Use a command-scoped approval when the agent sandbox
denies Docker or loopback. The wrapper checks the recorded writer, registers
its test job before startup and settles it after cleanup.

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --run-prepared-cpu /tmp/p28-local-rehearsal
```

[Campaign draft](../plan/28-campaign-draft-20261130.json), [prepared CPU gate details](plan28-prepared-capacity-20261130.md) and [verified Phase 2b source baseline](plan28-phase2b-source-delta-20261130.md).
