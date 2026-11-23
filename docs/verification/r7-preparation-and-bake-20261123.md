# R7 preparation and manual launch handoff — 2026-11-23 UTC

The selected artifact-backed Nebius R7 path is implemented and locally verified.
Hardware qualification is still open: the first L40S image bake failed before installation,
all temporary resources were independently verified deleted, and no R7 suite has launched.
The user now requests runnable commands and a handoff to a new coding agent. Do not start
another paid attempt from this predecessor chat.

## Implemented scope

The L40S provider profile, capacity/freeze mode, real-preflight receipt gate and one-placement
catalog are connected to the `r7` suite row. GPU-01..04 run through the echo lifecycle,
real speech transcription and HTTP LLM streaming fixtures. Judgments require exact device
identity, fresh GPU samples/model-memory rise, settled sessions, recycle baseline and
client/gateway timing. Missing observations or release errors fail the row. No AWS GPU or
CPU fallback can qualify it. Each paid plan is bound to a single-use budget claim.

The fixture client uses the pinned Speaches protocol and vLLM streaming protocol; images and
model revisions are in `apps/fixtures/r7-models.json`. Final pack:
`dist/r7-assets-20261122-c`, agent SHA256
`d73e7fd556ce000ec619f3c9bd663bc15148e84d1af4cc421169d77baa201c16`.
All release source/artifact hashes passed the final offline launcher check.

The full Go race suite passed with PostgreSQL 17, MinIO, Docker and ClickHouse; its bounded
log is `dist/r7-session-20261122/full-go-race-final.log` (`GO_TEST_EXIT=0`,
`CLEANUP_CONFIRMED`). Build/vet, Go lint (zero issues), Python checks (592 passed,
7 skipped), formatting and simulated GPU lifecycle checks passed. The corrected bake transfer
also passed focused bake/authorization checks. The operator launcher passed shell syntax,
ruff, real-source offline hash validation and a simulated-cloud freeze/validation using the
final artifact pack (7 AWS Standard vCPUs, zero AWS GPUs, one Nebius L40S). These are local
checks, not GPU qualification. The simulated freeze never writes an admissible live receipt.

Localstack lifecycle check `20261123-0150-729f` passed and cleaned. Two optional artifact-free
HTTP rehearsal attempts (`20261123-0156-89d9`, `20261123-0159-02b4`) failed and cleaned;
prepared serving currently requires an artifact manifest. All selected R7 fixtures contain
artifact bundles. The user explicitly deferred unrelated/optional fixes; do not expand this
path before attempting R7.

## Failed bake and corrected packet

Read `dist/r7-session-20261122/bake-b/result.json` whole for the actual result.
Bake `r7img-20261123-b` failed after a 600-second SCP upload timeout before runtime
installation. `cleanup.verified_empty=true`, every run-owned temporary resource/rule/image
listing is empty, errors is empty, retained_image is null. The $5 reservation is consumed;
it is not actual billing evidence and does not authorize a retry.

The corrected recipe uploads only the agent/profile/manifest/script and downloads the same
size- and SHA256-pinned vendor packages directly on the builder over HTTPS. It retains
certificate verification, bounded downloads, one create attempt and verified cleanup.
Read-only review by GPT-6 Luna medium found no selected-path transfer or launcher API blocker.

Final immutable corrected packet: `dist/r7-session-20261122/image-plan-d.json`, plan SHA256
`cec99e90053ba3ea662f0ad97ddb6af6b8c00d9c803c0c86474086dae5dd9e30`.
This additionally pins the operator launcher, public config, Nebius template, suite and
infrastructure sources. Earlier packets a/b/c remain for history; do not execute them.
D is not authorized or claimed merely by existing on disk.

The GPU is **one NVIDIA L40S 48GB**, `gpu-l40s-a / 1gpu-8vcpu-32gb`, Nebius eu-north1.
The base is driverless Ubuntu 24.04 `computeimage-e00xp676xfsp3nnn62`, resource version 1.
The bake installs pinned driver 575.57.08, Docker 28.3.0, toolkit 1.18.0, checks host/CDI
UUIDs and the shipped worker preflight, then retains only a qualified image. Temporary
VM/disk/group/rules are removed. Retained-image storage charges are not verified by the
compute reservation ledger.

## Commands and successor protocol

The new agent must first claim the newly released handoff in the same checkout, using its
real native chat ID (or a distinct alternate-agent session ID). Writer preference is
GPT-6.1 Sol high. Any reviewers must be cost-effective GPT-6 Luna medium and read-only.
Do not create a worktree, switch branches, commit/push or discard dirty files. Preserve the
modified root `sema-app` binary; never stage it. No need to repeat the broad test suites.

Offline check (no authentication, cloud calls or paid resource creation):

```sh
bash /Users/rakshitdwivedi/SemaphoreInf/dist/r7-session-20261122/launch-full-r7.sh --check
```

After the successor claims ownership, the user runs this in the **shared Codex terminal tab**:

```sh
bash /Users/rakshitdwivedi/SemaphoreInf/dist/r7-session-20261122/launch-full-r7.sh --run --approve-costs
```

That explicit operator action approves one corrected bake capped at $5 and one R7 run
capped at $20. Including the failed bake, workflow reservations become $30; cumulative
reservations become $284.309999 if both new stages are claimed. Current reservations are
$259.309999, not verified spend. No new authorization/reservation has been added for D.
There are no automatic paid retries. If D fails, the launcher stops before R7.

The launcher loads existing Auth0 identity/Keychain material and refreshable AWS CLI
credentials into process environment without printing them; AWS profile `w0-console`,
expected account `014498623375`. It uses the existing Nebius CLI sign-in. AWS MCP's separate
session was expired; it is not the launch path. If authentication has expired, renew it,
then inspect the current attempt before rerunning anything. Auth0 browser sign-in may need
the user once during startup. No secret belongs in a report, packet or terminal command.

After a successful bake and verified cleanup, the same command freezes a separate R7 plan
using that image and real-device receipt, validates its pins, registers/claims one run,
launches GPU echo/Speaches/LLM through hosted ingress, then verifies teardown. The existing
AWS CPU control plane is part of this R7 environment; the only GPU is the Nebius L40S.
The final R7 plan is created after the bake's image ID exists; no final plan is claimed now.

Evidence paths:

- Corrected bake: `dist/r7-session-20261122/bake-d/result.json` and `preflight.json`.
- Final run packet: `dist/r7-session-20261122/plan-r7.json`.
- Full run: `dist/r7-session-20261122/run-r7/result.json`.

## Bakes D, E and F: three different failures, one real product defect (2026-11-23, late)

Read each `result.json` whole before drawing conclusions; cleanup was verified empty and no
image was retained in any of them.

- Bake D failed at the provisioning script's `expected four frozen NVIDIA packages`: the pinned
  NVIDIA release archive contains seven debs; the script's count check was a packet defect.
  Fixed by selecting exactly the four runtime packages by name (`libnvidia-container1`,
  `libnvidia-container-tools`, `nvidia-container-toolkit-base`, `nvidia-container-toolkit`),
  version-pinned, refusing unknown packages.
- Bake E got ~90% through provisioning (driver attested, toolkit installed, Docker running,
  helper image pulled) and failed at the shipped `sema-app worker-preflight`: "Docker could not
  start the exact CDI device probe". The agent discarded Docker's stderr, so bake F added
  diagnostics (run the same probe with stderr captured, one Docker-restart retry, full state
  dump into `provision.log`).
- Bake F captured the real error: `runc create failed: ... error running createContainer hook #0`
  with `nvidia-cdi-hook` failing to open the OCI bundle `config.json`: permission denied.
  CDI device resolution itself was fine (`nvidia-ctk cdi list` shows `nvidia.com/gpu=GPU-…`).

Root cause: an NVIDIA-documented incompatibility. Under a user namespace, the CDI
`createContainer` hook runs as the remapped user and cannot read the root-owned OCI bundle
(NVIDIA container toolkit issue 648; GPU Operator CDI docs "Known Issues"). The preflight
required userns-remap *and* probed GPUs via CDI `--device`, which cannot both hold. It had only
ever been tested against fake Docker shims (`local-hosted-gpu-path-20261122.md`), so bake E was
its first real-device execution.

Contract fix (adopted 2026-11-23, user decision):

- `--gpus device=<uuid>` is the platform GPU injection contract; it is what `app_replica.go`
  already uses and its legacy runtime hook runs as host root, compatible with userns-remap.
- `worker_preflight.go` now attests exactly that contract (remap check unchanged, GPU probe via
  `--gpus device=<uuid>`), and surfaces the underlying command stderr in preflight errors.
- CDI `--device` is unsupported on our workers while userns-remap is enabled; the CDI spec stays
  generated on the image for diagnostics and as the future path if NVIDIA fixes hook execution
  or the isolation model changes (Kata/gVisor).
- Rebuilt release packet: `dist/r7-assets-20261122-d` (`sema-linux`
  `a10210a324cc070252bcf220d1a454665dd6a65279a10ab84f10f9cf1b7948ae`); model bytes reused from
  assets-c; provenance delta is `cmd/sema-app/worker_preflight.go` only.
- `cmd/sema-app` passes `go test -race -count=1` with the updated preflight tests.
- Frozen corrected packet: `dist/r7-session-20261122/image-plan-g.json`, plan SHA256
  `babc76390a8216b60935366071342ec5428f743afd65945bd9b508b148be6484`, budget prior
  274.309999, envelope 5 (bake) + 20 (R7). Plans a–f are consumed; do not execute them.

## Bake G: the corrected preflight passed on real hardware (2026-11-23, late)

Bake G (`result.json`) failed only at the bake runner's own independent GPU recheck, which
still used CDI `--device` (`nebius_gpu_bake.py`). The provisioning log proves the shipped
`sema-app worker-preflight` exited 0 — the first real-device pass of the GPU preflight, under
the `--gpus` contract: driver attested (`GPU-bde2968d-…, NVIDIA L40S, 46068, 575.57.08`),
toolkit 1.18.0 installed as the four runtime packages, Docker 28.3.0 running under
userns-remap, helper image pulled, `os-packages.txt` written (only happens after the
provisioning command exits 0). Cleanup verified empty, no retained image.

Fix: the runner's host-vs-container recheck now uses the same platform contract
(`--gpus device=<uuid>`); the `cdi_uuid` key keeps its name (historical) but holds the
in-container UUID seen through that contract. Frozen packet H:
`dist/r7-session-20261122/image-plan-h.json`, plan SHA256
`dadbcc00d07bf3ac9aa18dfbdf3b06131e77205fe7be86692bf010c43b1df1be`, budget prior 279.309999.
Plans a–G are consumed; do not execute them.

## Bake H passed; R7 run 1 failed in fleet boot; R7 retry prepared (2026-11-24)

Bake H **passed**: qualified L40S image retained
(`computeimage-e00fae43gm3dbsnv4s`), real-device preflight passed with identical host and
in-container UUIDs (`GPU-ffb65f43-…`, 46068 MiB, driver 575.57.08) through the `--gpus`
contract under userns-remap, cleanup verified empty. Read `bake-h/result.json` whole.

R7 run 1 (`run-r7/result.json`, plan `204865421ea966de…`) failed before any workload:
`StopIteration` inside fleet bootstrap. Root cause (`staging_boot.py:102`): the bootstrap
looked up the fleet profile by the CPU name `nebius-cpu`, but a GPU fleet's catalog names it
`nebius-l40s` (`staging_nebius.py:122`) — R7 is the first GPU fleet boot. Classification:
harness defect; product untouched. Teardown verified empty across all 17 listings.

Fix: the bootstrap accepts either profile name (regression test added:
`test_a_gpu_fleet_boot_uploads_the_l40s_profile`). R7 retry packet prepared:
`plan-r7-b.json` will be frozen from the qualified image (no bake re-run; H's preflight
receipt is reused), run dir `run-r7-b/`. The launcher's allowance ceiling for the retry is
prior+45 (bake H $5 + failed R7 $20 + retry R7 $20 over packet I's basis), taking approved
reservations to 324.309999 when claimed — the operator's `--run --approve-costs` run is that
authorization. Packet I (`image-plan-i.json`, sha `3d139bec…ac4a`) is a bookkeeping re-freeze;
the bake is not re-run.

## R7 runs 2–4: fleet boot fixed, first workload reached, new product-side failure (2026-11-24)

Run 2 (`run-r7-b`, `8eea148d…`): the bootstrap allowlist rejected the GPU catalog — same
harness species. Run 3 (`run-r7-c`, `e10ba48a…`): repeated because the writer fixed the name
but guessed the catalog shape; `fleet_catalog` **drops `aws-cpu`** for GPU fleets, so the real
catalog is `["nebius-l40s"]` alone. Structural fix after run 3: `service-bootstrap.sh` derives
the required profiles from the pinned `providers.json` (no literal lists), and the regression
tests generate artifacts with the real generator
(`testdata/staging-fleet-catalog-gpu.json` + `test_staging_gpu_catalog.py` pin).

Run 4 (`run-r7-d`, plan `bf16b58a…`): **`role_startup` PASSED** — the controller booted with
the GPU catalog; the run reached `gpu-echo`, the first R7 workload ever executed. New failure,
product-side: `sema-cli image` exited 1 and `app status` returned **HTTP 404 organization
resource not found** (`allocations: []`, controller journal shows no placement refusals). The
operator's public IP moved `68.33.201.211/32 → 68.33.200.118/32` mid-run; the suite re-admitted
the new CIDR. Teardown verified empty (all 17 listings). Evidence:
`run-r7-d/result.json`, `run-r7-d/forward-{api,controller}.log`.

Diagnosis is the successor's first task: find how gpu-echo's organization is created (operator
sign-in vs bootstrap pilot org) and why the API saw none. Do not relaunch R7 before that is
diagnosed, fixed and locally verified; every further attempt is a fresh packet with explicit
operator approval. Ledger reservations total 364.309999; no retained compute beyond the
qualified image `computeimage-e00fae43gm3dbsnv4s`.

Evidence paths:

- Corrected bake: `dist/r7-session-20261122/bake-g/result.json` (plus `provision.log`,
  `preflight.json` and `os-packages.txt` when the bake reaches those stages).
- Final run packet: `dist/r7-session-20261122/plan-r7.json`.
- Full run: `dist/r7-session-20261122/run-r7/result.json`.

Do not edit frozen runtime sources while either paid stage is alive. Let the terminal run
and check final completion/cleanup, not continuous log output; notify the user only at full
completion, failure or required action. Terminal closure/signals invoke cleanup. If cleanup
is unverified, keep the registration and reconcile that run; never relaunch to hide it.
The suite supports authenticated `--attach --teardown-only` for its existing plan/workdir.
The retained qualified image is intentional; report it separately from temporary teardown.

Native Codex tools can open/read the shared terminal but do not expose a write API; CUA
explicitly denied Codex app control. The user must paste the command. Do not bypass that
boundary with AppleScript, private terminal handles or background execution elsewhere.
