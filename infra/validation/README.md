# Real GPU validation

First model: `openbmb/MiniCPM-o-4_5`. `pins.json` records its exact weights revision,
the vLLM-Omni v0.32.0 commit, and the linux/amd64 image digest.

Credentials are read from `MODAL_TOKEN_ID` and `MODAL_TOKEN_SECRET` in the process environment.
Never place their values in source, command arguments, result files or a checked-in environment file.
The initial interactive authentication used an in-memory client; no Modal credentials file was written.

```sh
uv sync --project infra/validation
# CPU-only: versions, vocoder dependency, pinned model download/cache.
infra/validation/.venv/bin/python infra/validation/run.py
# Opt into one bounded GPU attempt after CPU preparation succeeds.
infra/validation/.venv/bin/python infra/validation/run.py --gpu-smoke --budget-usd 5
```

Controls:
- CPU preparation precedes GPU reservation. Missing packages fail on CPU.
- One GPU, no automatic retry, no scaling, no persistent inference endpoint.
- Explicit CPU/memory limits; 900-second GPU lifetime, 600-second startup deadline,
  90-second smoke probe. Every owned sandbox is terminated in `finally`.
- CPU cache preparation has a 1,200-second deadline. The source bundle is limited to
  known source directories; credentials and repository metadata are excluded.
- A conservative compute-envelope estimate is checked before cloud authentication. This is
  not an account-wide billing limit; image-build, storage and other service charges may apply.
  Review actual usage in the service dashboard. The H100 must be recorded by `nvidia-smi`;
  platform upgrades must never be silently treated as the same benchmark hardware.

The probe records actual audio output, negotiated capabilities, simulated-player acknowledgment,
engine-resident reconnect, startup latency and GPU memory samples. The authority is explicitly
local/mocked. A short smoke does not prove a 60-minute soak, production directory fencing, media
quality, checkpoint restore or multi-session packing economics. Reports keep `qualification_complete=false`.

The first hardware-only attempt reached an H100 and was terminated immediately after diagnosing an
interpreter mismatch caused by adding Python to an image that already contains its own runtime.
The launcher preserves the original image interpreter and performs dependency preparation on CPU.

## Decoder compatibility and cumulative budget

The runtime overlay pins `ruamel.yaml==0.18.16` alongside `HyperPyYAML==1.2.2`. CPU preparation
loads a YAML canary and resolves every class referenced by the actual decoder flow.yaml.
Legacy vocoder namespaces are exposed through a narrow symlink bridge, avoiding a package/module
name collision. Engine source and pinned model files remain unchanged.

`docs/verification/gpu-budget.json` conservatively reserves compute across repeated launcher runs.
A new run is rejected before cloud authentication when its reservation exceeds `--budget-usd`.
Reservations are not actual bills and are not refunded automatically after a short failed attempt.
Any allowance increase requires explicit user approval; consult the current validation status first.


The third bounded H100 attempt passed. See [the report](../../docs/verification/gpu-validation-status.md).
Both model/engine source stayed pinned and unmodified. No GPU remains active. The next proposed
experiments require a separate explicit allowance; the cumulative ledger blocks another run at the
current allowance.

## Follow-up probes prepared locally (2026-11-04)

The smoke now waits for the response's terminal event after reconnect/truncation, cancels any
remaining generation, and retrieves the matching terminal assistant item. A 30-second finalization
window fits inside the 90-second probe. Reports retain only transcript length and item metadata;
retrieval is an inspection of stored history, not proof of exact audio/text alignment. An empty
transcript may be a conservative engine result. The old successful smoke artifact is unchanged.

The pinned contract explains the two-part finalization requirement:
[engine reference at our exact commit](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/docs/serving/realtime_duplex_api.md#using-duplexclient).

Preview costs without authentication, uploads, reservations or cloud allocation:

```sh
infra/validation/.venv/bin/python infra/validation/run.py --gpu-smoke --plan-only --budget-usd 7.10
infra/validation/.venv/bin/python infra/validation/run.py --gpu-endurance --plan-only --budget-usd 7.10
```

`--gpu-endurance` prepares an experimental session lifecycle workload: repeat real audio generation,
acknowledgment, reconnect, truncation and history inspection for at least 3,600 seconds, then run two
independent sessions concurrently. A failed cycle stops the workload. Each cycle has a 90-second
limit; the entire probe has a 3,780-second limit, startup has a 600-second limit, and the H100 container
has a 4,800-second limit. Its reservation is now $9.833333 including CPU preparation, using the launcher's
existing conservative rates. There are no automatic retries. This mode has only been tested locally.
It is **not** a continuous single-session context/window soak, a quality evaluation, or a packing
profitability benchmark; every result keeps those qualifications false. Session IDs are unique.

A short history probe now reserves $2.25 additional compute
with a 900-second GPU lifetime, before considering endurance. Neither follow-up is authorized by
the earlier approval for one retry. Source scope is unchanged; no cloud run was made while preparing
these probes. Local validation: 14 tests pass, including the actual runner on an in-memory engine
wire, rejection of wrong/unfinished history items, fail-fast workload behavior and offline cost plans.


The approved fourth cloud attempt timed out on history acceptance. It returned history events,
but the original completed-only filter excluded the cancellation terminal state. The local fix
accepts `cancelled` as terminal inspection (never as natural completion or exact heard-prefix proof),
and records safe identity/status/role metadata for rejected replies. Fifteen validation tests pass;
the correction has not been GPU-retested. See the status report for the preserved failed evidence.
The current reservation total is approximately $9.00 of the approved $9.20. No further run is scheduled.

## Strict history and continuous-session qualification attempt

The new `--gpu-qualification` mode first checks stored history at an engine-declared boundary and
verifies that a late full ACK cannot restore an unheard suffix. It then keeps **one session** alive
for 3,600 seconds under paced public speech/silence input, requiring recurring generated audio and
bounded cadence/memory growth. It is separate from lifecycle endurance. Preview it without cloud use:

```sh
infra/validation/.venv/bin/python infra/validation/run.py --gpu-qualification --plan-only --budget-usd 19.20
```

The prepared attempt reserves $9.833333 additional compute with an 80-minute H100 hard limit and no
retries. Attempt 5 ran with approval; stored history passed, but the soak stopped at 91.467 seconds on
missing recurring output. The corrected upstream-question workload is locally tested, not GPU-retested;
no retry is authorized. The recorded allowance also constrains the launcher;
a larger command-line number cannot override it. CPU reservation now uses $1.50/hour rather than
the former $1/hour, reflecting current Sandbox CPU/RAM rates. GPU reserve remains $7/hour.

The observation profile from the short failed soak keeps per-session reservations/checkpoint costs unknown and remains
ineligible for admission. Full qualification stays blocked by missing engine state hooks even if
these baseline tests pass. See [the exact plan and limits](../../docs/verification/wave2-gpu-qualification-plan.md)
and [the required state contract](../../docs/adr/0016-engine-session-state-qualification.md).


The approved corrected attempt 6 was interrupted by sandbox shutdown after a 23-minute/439-chunk
checkpoint. It did not complete the hour. Failure reporting now retains invocation/sandbox identity,
last in-memory checkpoint and status polled before cleanup; the sampler also captures visible host
RAM and stops near its limit. No extra progress files/JSONL recorder are created. These hardening
changes passed locally, not on another GPU run. All containers are stopped; no retry is authorized.
See [the exact interruption record](../../docs/verification/gpu-attempt-06.md).

## Full Wave-2 seal gate

The real runner is now the normal Python entry point; deterministic execution is explicitly
`semaphore_runner.testing`. See [production boundary and remaining blockers](../../docs/verification/real-runner-readiness.md).
No real-engine checkpoint, reversible pause or native-removal capability is inferred from test fixtures.

```sh
python3 infra/validation/preflight.py --require-seal-ready
infra/validation/.venv/bin/python infra/validation/run.py --gpu-seal --plan-only
```

The current seal preflight is blocked. `--gpu-seal` rejects before reservation, authentication or upload.
`--gpu-baseline` is the preferred name for the continuous-hour/public-history experiment; the historical
`--gpu-qualification` flag is an alias for that baseline, not full qualification. All existing budget and
cleanup guards apply, and no new allowance or run has been approved. The offline report contacts no cloud
service and adds no progress recorder.

## Bounded current-candidate engineering checkpoint

The separate `checkpoint` launcher tests implemented native controls before full qualification.
An offline plan validates the allowlisted bundle, engine manifest and frozen profile without cloud
contact; `--run` requires the recorded approved compute ceiling and locally configured Modal test
credentials. It never turns a partial experiment into a full-seal result.

```sh
infra/validation/.venv/bin/python -m infra.validation.checkpoint \
  --source /path/to/reviewed-patched-vllm-omni
```

CPU preparation checks actual image source hashes, decoder dependencies, fresh-process job/protocol
imports, the real HTTP/native-error bridge, and named primitive-only native RPC serialization. Validation
orchestrator/worker instrumentation is separately hashed. No generic insecure serialization fallback is
enabled. Final reports preserve refusals, and teardown occurs for both successful and failed probes.

The [latest checkpoint evidence](../../docs/verification/wave2-current-candidate-checkpoint.md) records
the user-authorized finite autonomous continuation and its exhausted three-H100 cap. The real worker
capture guard currently refuses deferred host-sample work. Implement and validate
[explicit quiesce settlement](../../docs/verification/deferred-host-sample-settlement.md) before the next
hardware capture attempt. This document grants no additional compute or qualification allowance.
## Cheap component checks before full-model validation

See the [validation ladder](../../docs/verification/validation-ladder.md) for the local CPU,
installed Linux runtime, weights-free CUDA and full-model gates and their limits.
`bash infra/validation/local_native_cpu.sh` prepares the pinned Linux CPU gate through Docker
(first build may pull a large amd64 image; not yet executed on the M2 development machine).
`infra/validation/.venv/bin/python infra/validation/cuda_components.py plan` is cloud-free.
Its separate `run` mode reserves $0.10 for L4 or $0.15 with `--gpu A10`, allowing one network-blocked,
weights-free device attempt only after installed-runtime CPU imports/native RPC and native KV codec
checks pass. Each container has a 120-second hard lifetime and a separate 60-second placement bound;
there are no retries or H100 fallback. This never promotes Wave-2 capability flags.

The [A10 component report](../../docs/verification/cuda-components-a10-20261106.json) passed real
CUDA copies/events/private RNG and native KV codec/attention checks. A separate full-model resident
baseline is available with `checkpoint --resident-baseline --component-evidence /path/to/report.json`.
It requires matching successful component evidence and verifies pause/resume/new audio without invoking
the known unsupported capture path. The default strict checkpoint still requires all component capture
receipts. See the [scope and evidence](../../docs/verification/cheap-gpu-and-resident-baseline-20261106.md).

For the next diagnosis, `checkpoint --resident-comparison --component-evidence /path/to/report.json`
plans an unpaused control followed by resident treatment with fresh processes in one bounded GPU
allocation. It requires completed audio, separate simulated playback confirmation and live native
progress; saved pause frontiers cannot satisfy it. CPU preparation imports the complete installed
orchestrator with the actual validation postlude before any GPU allocation. The first CPU canary
timed out, so this next GPU comparison is not ready or authorized by this documentation. See the
[confirmation plan and gate](../../docs/verification/post-resume-confirmation.md).

