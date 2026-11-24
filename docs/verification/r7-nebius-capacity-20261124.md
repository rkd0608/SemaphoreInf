# R7 workers timed out in the Nebius scheduler

November 24, 2026. Read-only Nebius inspection and local staging-harness verification after
taking over handover `51bf519238a537f861cd1a5e`. R7 remains unqualified on the selected
`eu-north1` / `gpu-l40s-a` / `1gpu-8vcpu-32gb` profile.

## Both counted failures

Nebius returned the complete operation histories with `compute instance operation list
--resource-id <id> --all`. Each create finished with gRPC status code `8` and compute service
error `NotEnoughResources`. Its `virtualMachine` violation reports a VM scheduling timeout and
names the requested preset `1gpu-8vcpu-32gb`. `retry_type` was `NOTHING`. Operation times below
are UTC on November 24.

| Run | Instance | Create operation | Created | Create failed | Delete requested |
| --- | --- | --- | --- | --- | --- |
| `s5-20261124-1201-c4e2` | `computeinstance-e00m0r3mm7f2575r3e` | `computeoperation-e00rtn17wdzerfhzjz` | 12:25:42.890853 | 12:32:03.400268 | 12:32:03.864324 |
| `s5-20261124-1240-1524` | `computeinstance-e00es75vnpzweb5aj6` | `computeoperation-e00md4rzgxwgqgc9ce` | 13:06:24.413693 | 13:12:04.673732 | 13:12:05.380734 |

Both creates failed before the corresponding app allocation moved to `terminating` and before
the controller requested deletion. The result files show zero starting or ready replicas and report
`exited_before_ready` for an allocation with no replica or dead-release record. The provider
operation identifies the failed stage as VM scheduling, before `gpu-echo` could launch. The
controller's synchronous create counters were zero because the initial API calls accepted the creates.
The earlier [booted-worker enrollment failure](r7-never-ready-20261124.md) remains a separate case.

The original suite results are in `dist/r7-session-20261124-fix/run-r7-failed-20261124-124021`
and `dist/r7-session-20261124-fix/run-r7-failed-20261124-132126`. The corresponding resumed
teardown receipts both record `verified_empty: true` and `errors: []`.

## Read-only capacity check

The complete tenant [resource advice response](https://docs.nebius.com/cli/reference/capacity/resource-advice/list)
returned one match for the exact selected profile at 09:28 EST. The on-demand data was marked
`DATA_STATE_FRESH`, with `limit: 8` and `availability_level: AVAILABILITY_LEVEL_LOW` from the
09:17:31 EST measurement. Nebius defines that level as a high risk of `NotEnoughResources`.
Reserved availability was `AVAILABILITY_LEVEL_LIMIT_REACHED`. The advice is time-sensitive and
does not reserve supply. [Availability levels](https://pkg.go.dev/github.com/nebius/gosdk/proto/nebius/capacity/v1#ResourceAdviceStatus_Availability_AvailabilityLevel).

Repeat the read-only `nebius capacity resource-advice list --parent-id <tenant-id> --all --format json`
check for this exact profile before committing to another test. The handover records 2 of 3 counted
attempts consumed and the remaining attempt canceled. A later run requires fresh explicit approval
and a fresh frozen claim. Plan `dcfc0ad4…` is consumed. The existing qualified bake
receipt records the L40S image `computeimage-e00yvydphmdbdepq06`. The ledger basis remains
729.309999 USD in reservations.

## Local correction

The staging harness now writes the operation history by VM ID into the private
`worker-evidence.json` file before suite teardown when a run-labelled worker appears in provider
inventory. It keeps `NotEnoughResources` and other asynchronous create statuses even with no
worker log. A failed operation lookup records the error and preserves the existing log, disk and
group captures. If a VM has already disappeared from the listing, use the retained resource ID
from an earlier snapshot to query operation history directly.

The handover's standalone poller supplied no instance captures. Its `compute instance list`
invocation used `--project-id`, which the installed CLI rejects. The staging harness uses
`--parent-id` for inventory and `--resource-id` for operation history.

Local verification ran `test_staging_w0.py` and `test_staging_target.py` with local loopback
enabled: 58 passed, 1 skipped. The provider reads created no resources and the suite was not rerun.

## Launch preparation after the user's run request

At 09:32 EST, the exact preset still reported fresh on-demand `LOW` and reserved
`LIMIT_REACHED`. The full tenant capacity block group listing contained zero groups. Nebius
reports the retained image `computeimage-e00yvydphmdbdepq06` as `READY`, with a 60 GiB minimum
disk. The public-registry preflight verified the pinned `gpu-echo`, `speaches` and `http-llm`
image proofs.

At 09:35 EST, complete live quota listings confirmed `compute.instance.gpu.l40s` limit 8 at
both tenant and project scope in `eu-north1`. The regional VM count limits were 2 at tenant
scope and 10 at project scope. All four quota records were `STATE_ACTIVE` with `0.00` percent
usage, and the project's complete VM inventory was empty. The advisor still returned `LOW`
on-demand availability for `gpu-l40s-a` / `1gpu-8vcpu-32gb` and provided no positive `available`
count. It reported `LIMIT_REACHED` for reservations. The requested single VM fits the quota.
[Nebius availability fields](https://docs.nebius.com/compute/virtual-machines/capacity-advisor).

Refreshed the offline launcher pins against the existing 729.309999 USD ledger basis. The
launcher offline check now passes with bake plan `4be3a5be…` and 21 required standard EC2
vCPUs. Archived consumed suite plan `dcfc0ad4…` byte for byte. The launcher can freeze a new
suite plan when execution is approved. The retained bake receipt is eligible for reuse, so
the applicable suite envelope is 20 USD. No suite was launched.

Nebius documents that a matching active reservation can supply a VM without changing its
hardware. The current controller leaves the reservation policy unset, which uses Nebius's
default `auto` behavior. Nebius must confirm whether it can supply one VM for the exact R7
preset and what terms apply. The R7 suite window is up to four hours.
[Nebius reservation workflow](https://docs.nebius.com/compute/virtual-machines/reservations).

## Alternate on-demand presets

At 09:38 EST, the complete tenant advisor result showed all eight listed L40S presets in
`eu-north1` at `LOW`. One `gpu-h100-sxm` / `1gpu-16vcpu-200gb` VM in the same region is
the closest alternate by region and GPU count. The advisor rated it `HIGH` on both
`fabric-2` and `fabric-4`, with `available: 8` in each advisory row. Those values describe
the same tenant quota and are not additive. Advisor data reflected the 09:17:31 EST
measurement and is subject to change. [Nebius capacity advisor](https://docs.nebius.com/compute/virtual-machines/capacity-advisor).

The staging validator, retained image receipt and GPU acceptance checks pin the L40S
profile. H100 would be a separately frozen qualification target with an H100 device
profile, a matching real-device preflight and its own cost envelope. An H100 pass would
establish the tested workload and lifecycle checks on H100. L40S qualification would
remain open. No profile change or paid run was made during this comparison.

## Quota cross-check for alternate GPUs

At 09:42–09:44 EST, the tenant's live `eu-north1` H100 allowance returned `limit: "8"`,
`STATE_ACTIVE`, and `usage_percentage: "0.00"`. Direct lookup of the R7 project's H100
allowance returned the quota entry with `spec.limit` omitted. Nebius documents that this
means the project has no separate cap. The project catalog lists `gpu-h100-sxm` with
`1gpu-16vcpu-200gb` and binds it to `compute.instance.gpu.h100`. The tenant has two VM
slots with zero usage. The single-H100 scope fits the existing quota.
[Nebius project quota semantics](https://github.com/nebius/nebius-physical-ai/blob/main/docs/configuration.md).

| GPU and region | Tenant GPU quota | Single-GPU on-demand advice |
| --- | --- | --- |
| H100 in `eu-north1` | 8, 0% used | `HIGH`, 8 on each of fabrics 2 and 4 |
| H200 in `eu-west1` and `us-central1` | 8 in each region, 0% used | `HIGH`, 8 in each region |
| H200 and L40S in `eu-north1` | 8 each, 0% used | `LOW` |
| RTX PRO 6000 in `eu-south1`, `uk-south2`, and `us-central1` | 8 in each region, 0% used | `LOW` |

The active projects in the two `HIGH` H200 regions have no separate H200 or VM cap.
Those placements would also change the R7 region. No quota request, configuration change,
or GPU launch was made during these reads.

## H100 run packet prepared

The user selected H100. The H100 packet pins one `gpu-h100-sxm` / `1gpu-16vcpu-200gb`
VM in the existing `eu-north1` project, the same three pinned customer fixtures, and
the existing GPU-01 through GPU-04 acceptance checks against the H100 device profile.
The local pack reused verified executable and model bytes. Offline packet validation,
a simulated full suite freeze, and all three public-registry proofs passed. Focused tests
passed with 90 passed and 1 skipped. The operator address changed and the H100 packet's
SSH restriction was refreshed to the current single IPv4 address.

The H100 bake plan `69a6ba16…` is staged at
`dist/r7-session-20261124-h100/image-plan.json`; the same directory holds its launcher.
The read-only Nebius preflight found two of five image slots used and the source image
ready. H100 availability remained `HIGH` on fabrics 2 and 4. The AWS MCP session reported
expired credentials. The launcher's independent credential bridge verified the expected
AWS staging account. No paid stage has started. The proposed maximum reservation is
$30 for one $10 bake and one $20 suite, two hours per stage including cleanup.

## H100 run result and failure retention

Run `s5-20261124-1506-6744` passed the H100 bake, fixture image checks,
AWS infrastructure and role startup. Nebius finished the worker VM create successfully.
GPU Echo reported `never_ready` before any replica enrolled. The suite returned
`partial` and verified teardown empty with no errors.

The H100 operator launcher now uses `--keep-on-failure` for future suites. A failed
suite preserves its diagnostics and stays registered for manual `--attach --teardown-only`.
Successful runs clean up automatically. The existing bake receipt is retained. The
updated packet passes offline validation and all five focused failure and cleanup tests pass.

## H100 startup failure diagnosis

Read-only recovery of 1,791 retained serial log records for worker
`computeinstance-e00a4eg2vbgybeabxm`, run `s5-20261124-1506-6744`.
The VM create finished at 10:33:24 EST with an empty success status.
At 10:33:52, cloud-init warned that YAML loading returned a string where it expected a
mapping, then reported empty cloud configuration for `part-2`. It finished its final
stage at 10:34:16. There were no Semaphore worker boot-stage log lines. The application
remained `waiting_for_replica` with zero replicas and the controller released the
allocation as dead at 10:42:33.

The Nebius launcher hands a raw `#!/bin/sh` worker bootstrap to `CloudInitUserData`.
The VM treated that part as cloud config and skipped the bootstrap, which is the
source-backed explanation for why the worker never reached enrollment. The audit record
includes the user-data field but did not expose its contents in this read. Nebius shows
a `#cloud-config` mapping for the SDK field in its documentation.
[Nebius VM user data](https://docs.nebius.com/compute/virtual-machines/create).

There is also a separate network blocker in the deployed configuration. The
retained pre-destroy Terraform state shows one public ALB ingress rule, admitting
TCP 443 from the operator's /32 alone. The worker's observed public address falls
outside it. The Nebius profile uses the public API origin for enrollment, so the
rule would block that connection once the worker bootstrap runs. No network failure
was observed inside the worker on this attempt.

The harness's post-failure log capture also failed to parse the CLI's multiple
JSON records as one document. Querying the retained records directly recovered the
boot evidence after deletion. No paid run or code change was made for this diagnosis.

## H100 fast-iteration bake and suite

The operator approved one $10 image bake and one $20 suite for the corrected packet.
Bake `r7img-h100-fast-1124-161738` passed on an NVIDIA H100 80GB HBM3 with matching
host and CDI GPU UUIDs. It verified the new agent `f24bc1ce…`, retained image
`computeimage-e00d005hk4an8k7bxv`, and verified cleanup of all temporary resources.
Suite `s5-20261124-1631-9e20` froze as `b3b66059…` using that image and started at
11:31 EST. The suite keeps a failed environment for manual teardown. The combined
claims bring the ledger to 789.309999 USD in reservations.

Terraform apply, role startup and Auth0 approval succeeded. Nebius accepted the first
GPU Echo worker create at 11:55:33 EST and completed it at 11:56:34 EST with an empty
success status. At 11:57:28 EST, cloud-init ran the generated `runcmd` and reported
`/run/semaphore/worker-bootstrap: Permission denied`. `scripts_user` failed. The agent
emitted no bootstrap or enrollment events. The serial records establish the direct
execution failure. They do not establish the VM's `/run` mount options.

The runner now recognizes this serial message during slot wait. A locally tested
controller patch makes cloud-init pass the private `0600` runtime script to `/bin/sh`
and keeps the script's self-removal and agent digest checks. It is staged in
`dist/r7-session-20261124-h100-fast/next-controller-candidate/bootstrap-via-shell.patch`.
Go tests for the Nebius provider and `sema-app` passed with the patch in a local overlay.
The Linux amd64 build passed and its SHA-256 is recorded in the adjacent
`controller-candidate.json`. The candidate remains local and has not been tested on a VM.
The frozen deployed source files are still available to the normal manual teardown
validator. That validator and four focused Python log/evidence tests passed.

The suite returned `partial` at 12:06 EST. The controller classified the allocation
as `never_ready`, ten minutes after the worker VM create finished. The GPU Echo smoke
measurement, Speaches and streaming LLM did not run. The suite receipt says
`teardown.verified_empty: false` with `teardown.kept` set. The environment remains
registered for explicitly requested teardown.

After the controller requested a replacement worker, the operator-side CLI reused the
suite's existing session to suspend only the disposable GPU Echo app. Its original
revision, captured logs and AWS staging environment are available for inspection.
The API readback confirmed `admission_mode: suspended` and `open_sessions: 0`. At
12:08:59 EST, the all-page Nebius listings showed no instance or disk for this run.
