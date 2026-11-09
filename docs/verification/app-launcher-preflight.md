# B5 app campaign launcher — local preflight, 2026-11-08

## Delivered executable path

`infra/validation/app_run.py` now implements the bounded outer-provider lifecycle
for the [pinned Qwen plan](qwen-app-proof-plan-20261108.json). It validates locally
by default. It imports/contacts the provider only on explicit `--run`, after
credential availability, output/registry checks and a fresh matching single-use
ledger claim. No approval record or allowance was added during this build.

The upload contains only the static `sema-app` binary, app spec, native workload
contract, in-container job/client, plan and outer-owned receipt. It contains no
model packages, integrated runner, protobuf adapters, credentials or transcripts.
Binary/app/probe/source hashes and the entire plan digest are checked. The job
can import from this bundle alone, without repository Python packages.

One CPU allocation must pass and terminate with a terminal receipt before the
only GPU allocation may be created. CPU preparation:

- makes the binary executable and runs spec/receipt validation on CPU;
- checks the actual native command with its original dispatch arguments plus
  `--help=all`, then checks required flags and the bundled deployment config;
- downloads the exact model revision into the existing shared pinned-model cache;
- verifies the speech WAV hash and format, converts 16 kHz mono PCM16 to 24 kHz
  using a deterministic DC-normalized 32-tap Blackman-windowed sinc, and records
  the actual wire PCM hash, rate, length and resampler identity.

The native command's full argument list matters: the pinned upstream CLI dispatches
away from Omni when `--omni` is absent, and its grouped help can omit flags unless
`--help=all` is requested. This was caught by source review before any provider run
and is covered by a CPU-preparation regression. Only help is invoked on CPU; the
serving command in the app spec is not changed.

The GPU job verifies exactly two H100s with stable UUIDs, starts the existing
contained gateway, sends the native 24 kHz/client-commit voice workload, and requires
nonempty/nonsilent audio plus natural response completion. The first client close
must cause an automatic restart and a ready second admission. The second fresh
response ends by gateway shutdown with its connection still open, avoiding an
unnecessary third engine load. Usage must match the two gateway session IDs,
expected tenant/app, and finite positive session-minutes.

Operator status now exposes restart count and the original GPU idle baseline for
single contained replicas. The job requires baseline identity across restart and
same-device idle memory after final process shutdown. The outer report refuses a
bare `status=pass` without the voice and physical-release receipts. Process cleanup
and outer-container termination remain separate; this does not claim per-session
outer-container replacement or provider-level GPU pool scaling.

The outer provider status is read **before** termination, and cleanup is accepted
only with a terminal exit receipt. Allocation intent is registered before create;
returned/reconciled IDs are recorded before use, and metadata updates do not renew
the original deadline. A failed or ambiguous create is never retried. Exact run/
phase tags may find an owner to terminate; an empty list is not absence proof and
leaves the registry unsafe for handoff. Any failed CPU phase, uncertain cleanup,
registry failure or code/input drift prevents another allocation.

Volume data becomes persistent on termination; the next phase mounts only after
that receipt. This matches the provider's documented final-commit behavior.
[Filesystem/Volume documentation](https://modal.com/docs/guide/sandbox-files).
Model and wire-data commitments are rechecked in the GPU phase; corrupt/stale
prepared input is refused before starting the app.

## Local evidence and limits

Passed:

- full `go test -race ./...` and `go vet ./...`;
- full validation harness: **335 tests**;
- affected Python lint/format checks;
- a real local WebSocket server for the native voice client's library/wire path;
- fake-provider authorization, CPU-failure gating, ambiguous-create reconciliation,
  unconfirmed termination, status-before-cleanup and isolated-bundle tests;
- resampler duration/DC/voice-band sine checks, native response identity/completion/
  silence refusals, fake-device orchestration and failed-idle-baseline refusal.

These are local/synthetic voice and fake-device checks, not model or GPU evidence.
The [latest actual CPU image proof](cpu-container-entry-20261108d.json) also passes
two admitted echo sessions, fresh instances after recycle, inner shutdown while
its outer image remained alive, then confirmed outer removal. No owned local test
containers remain. The contained app does not receive the gateway's private
control/session environment variables. Engine output is available for diagnostics;
known generated gateway tokens are redacted from reported log tails. This is not
a claim of hardened isolation within a shared container.

The Linux/amd64 executable and refreshed source/plan hashes are ready for review.
The actual provider image canary, pinned model/cache read, model voice output and
real GPU baseline/outer receipts remain untested. All actual provider/GPU work is
still gated. MiniCPM-o and its frozen profile remain unchanged/paused.

## Exact proposed run

Plan digest: `d51341fca6d7a1c6b6a5449c55791e528d5159e5c548341f12b55be386af2aa7`.

- One CPU prepare container, maximum 1,800 s.
- At most one exact `H100!:2` container, maximum 4,200 s.
- No retries, fallback devices, quantization, offload or model/engine patches.
- Proposed compute reservation **$21.333333**; request up to **$21.34** additional
  compute allowance. Existing reservations stay **$150.143333** until approval.
  The plan's proposed cumulative reservation is **$171.476666**, not billed spend.
  CPU/memory are included in both phases; storage/egress are outside this compute
  envelope. The original checked rate assumptions remain linked in the plan.

`implementation_ready` is true. `launch_ready` remains false because explicit
run approval, a new plan-matching authorization, an allowance entry and fresh
process-only test credentials are still missing. Neither plan validation nor
successful local tests renew a consumed approval.

Offline validation (no provider SDK import/contact or ledger mutation):

```sh
infra/validation/.venv/bin/python infra/validation/app_run.py \
  --plan docs/verification/qwen-app-proof-plan-20261108.json \
  --binary /tmp/sema-app-b5-amd64
```

After explicit approval only, record its actual instruction, the plan digest,
prior reservation, cap and `maximum_attempts: 1`/`no_retries: true` under a fresh
`campaign_*_authorization` linked to the standing campaign record. Raise the
working allowance within the approved additional amount, register the overall
launcher job, and make fresh test credentials available only as
`MODAL_TOKEN_ID`/`MODAL_TOKEN_SECRET` in its process environment. Then invoke the
same command with `--run`, that authorization key, the matching cumulative ceiling,
current owner and a new output report path. Existing output files are refused.

After any result, retain the reservation, record the outcome and cleanup, and
report before any new run or serving fix. Uncertain creation/cleanup keeps active
ownership and must be reconciled; do not dispatch a handoff or blindly retry it.

## B5 result, 2026-11-08: FAIL before the model loaded (engine startup), cleanup confirmed

[gpu-qwen-app-proof-20261108.json](gpu-qwen-app-proof-20261108.json), authorization
`campaign_b5_qwen_black_box_app_proof_authorization` (user: "Yes, approve it").

- **CPU prepare: pass.** All image canaries passed (binary, spec receipt, command help, bundled
  deploy config, native voice import). The pinned snapshot was cached and the stimulus prepared.
- **GPU phase: fail,** with `entry_exited_before_ready`.
  - The app ran `vllm serve Qwen/Qwen3-Omni-30B-A3B-Instruct --revision 26291f79…` under
    `HF_HUB_OFFLINE=1`.
  - vLLM-Omni's `omni_snapshot_download` (`omni_base.py`) pre-downloads a repo ID via
    `download_weights_from_hf_specific(..., cache_dir=None)` **without the revision**, so Hugging Face
    resolved `main`.
  - Prepare cached only `snapshots/<pinned sha>`, which records no `main` reference. The lookup raised
    `LocalEntryNotFoundError`, and the engine exited about 3 s after start, before any weights loaded.
- **Cleanup:** both sandboxes terminated (provider status before cleanup: running; exit 137 on our
  terminate). The same two H100s were at 4 MiB before and after. No sessions or usage records.
- **Spend:** $21.333333 reserved and retained; cumulative **$171.476666**, not billed spend.

**Candidate fix, not applied:** serve from the pinned local snapshot path instead of the repo ID. This
is the pattern the MiniCPM harness already used; vLLM-Omni skips the pre-download for local paths.
The Hugging Face cache is unchanged, and pinning is kept by path. Recording a `main` reference in the
offline cache is the alternative, but it is less honest about which revision runs.


## B5 fix and rerun proposal, 2026-11-08 (local only, not run)

The candidate fix above is now applied (user: "Yes, fix and prepare"). Nothing ran on a provider,
no authorization was claimed and the allowance is unchanged.

- **App spec** ([qwen3_omni.json](../../apps/examples/qwen3_omni.json)): the app serves
  `/cache/hf/models--Qwen--Qwen3-Omni-30B-A3B-Instruct/snapshots/26291f79…` with
  `--served-model-name Qwen/Qwen3-Omni-30B-A3B-Instruct`. `--revision` is kept. Clients still see
  the repo name.
- **Probe** ([qwen3_omni_voice.json](../../apps/probes/qwen3_omni_voice.json)): a new `model_cache`
  block names the repo, revision and cache subfolder. It is test-harness data, not platform code.
- **Launcher job** (`app_job.py`):
  - CPU prepare refuses a spec that does not serve the pinned snapshot path, before any download.
  - It checks that the download landed in that exact folder and that `config.json` is present.
  - The help canary now also requires `--served-model-name`. Help now runs with the snapshot
    present.
  - The GPU phase refuses a missing snapshot before sampling any device.
- **Plan builder** (`app_plan.py`): `check_model_cache` requires all of these to agree, and the plan
  records `model_cache.snapshot_path`:
  - the served path;
  - the `--revision` value;
  - the served model name;
  - the probe session model.

**Checked against the exact engine source** (vLLM-Omni `5917730a`): every local-directory path
skips the Hub.

- `omni_snapshot_download` returns an existing path unchanged.
- `stage_init_utils._resolve_model_to_local_path` and the tokenizer subfolder lookup in
  `arg_utils` both short-circuit on `os.path.isdir`.
- The chat template is read from `<path>/chat_template.json` first. Under the old repo-id route,
  its `local_files_only` lookup would also have missed, because no `refs/main` existed.
- Pipeline selection uses `config.json` `model_type` (`qwen3_omni_moe`). The basename name-match is
  only the last fallback, so the hash-named folder does not matter.

**Tests:**

- 5 new regressions, written RED first:
  - prepare downloads only the pinned repo and revision;
  - a spec that serves by name is refused with no download;
  - an incomplete snapshot is refused;
  - the GPU phase refuses a missing snapshot before devices;
  - the plan refuses a spec that serves by name.
- All 339 validation tests and the Go `appspec` and `sema-app` tests pass.
- ruff check and format are clean.

**Rerun proposal:** [qwen-app-proof-plan-20261108b.json](qwen-app-proof-plan-20261108b.json).

- Offline `app_run.py` validation: valid. `plan_sha256`
  `420841347647646bc821d559f3a3653879ba544f81f57e02c31170dcb327d1c3`.
- Binary `/tmp/sema-app-b5-amd64`, sha256 `8df3d215…f3b328d60`. The Go code is unchanged.
- Same envelope as run 1: CPU 1800 s and GPU 4200 s on `H100!:2`, $21.333333.
- Prior reserved $171.476666, proposed cumulative **$192.809999**.
- The run-1 plan file stays as evidence of what ran.

A rerun needs fresh user approval, a new single-use ledger authorization for that `plan_sha256`, an
allowance raise to cover it, and process-only test credentials.

**Remaining risk:** this fixes the observed startup failure only. Later stages (weight load on 2×H100,
the duplex deploy config, realtime session, restart reuse) are unproven on this path.

## B5 rerun result, 2026-11-08: PASS (base-tier serving and restart reuse)

[gpu-qwen-app-proof-20261108b.json](gpu-qwen-app-proof-20261108b.json), authorization
`campaign_b5_qwen_black_box_app_proof_rerun_authorization` (user: "Yes, approve it"). Plan
`420841347647…d1c3`, reservation `4560323854cc48cb886d504c27706f23`.

- **CPU prepare: pass,** in sandbox `sb-01M6XVB6614KGKK9KYK6S5VEYQ`. All image canaries passed,
  including `--served-model-name`. The pinned snapshot and `config.json` were present.
- **GPU phase: pass** on the exact `H100!:2`, in sandbox `sb-xkt4VeezumHe1NRnnwZr6D`.
  - vLLM-Omni's unmodified image served the pinned local snapshot through the generic pass-through
    gateway.
  - **Session 1**, replica instance `0:0`: one native realtime voice response, `completed`.
    - 4,814,250 bytes of PCM16 at 24 kHz, about 100 s of audio, with peak 19583 (not silent).
    - 51 audio deltas and 339 transcript deltas.
    - The client then closed the session.
  - **Automatic restart:** exactly one, contained. Both GPUs (same UUIDs) were back at their 4 MiB
    idle baseline before the new instance started.
  - **Session 2**, instance `0:1`: a fresh native session and response ID with the same event
    counts. The gateway shut down with the connection still open.
  - Both sessions returned byte-identical audio (sha256 `4cd673ab…`). This is consistent with
    deterministic decoding of the same input on a freshly restarted engine. Their session and
    response IDs differ.
  - **Usage:** exactly two records, one per gateway session. Reasons were `closed` and
    `gateway_shutdown`, about 0.26 session-minutes each.
  - The GPUs were at 4 MiB before and after. Cleanup was confirmed, and the registry was
    reconciled.
- **Timing:** each engine start took about 4 minutes. The whole GPU phase took about 11 minutes,
  well under the 4200 s limit.
- **Spend:** $21.333333 reserved; cumulative **$192.809999**. These are reservations, not billed
  spend.

**What this proves:** a 30B realtime voice model in its provider's own container can be onboarded
with only an app spec, then served, recycled to a clean GPU baseline, re-served and metered.

**What it does not prove:**
- full-duplex conversation (the probe is turn-based);
- multi-session packing;
- durable or multi-node control or crash recovery;
- latency or quality targets;
- any second model stack, which B5 still requires.

`qualification_complete` stays false.
