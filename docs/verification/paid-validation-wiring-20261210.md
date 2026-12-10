# Paid validation wiring

2026-12-10 ET. Offline preparation only. No paid run or provider mutation.

The canonical operator index is generated from the existing native suite M0 rows and Plan 28
dispatch windows, rather than copying their workload lists into a second runner:

```sh
infra/validation/.venv/bin/python infra/localstack/paid_validation.py \
  --out /tmp/sema-paid-validation-index.json
```

This command only writes JSON. It has no launch/apply flag and does not obtain cloud credentials.
Each execution group lists its existing runner/selector or dispatch window, workload names,
topology, prerequisites and required evidence. The index refuses unknown workload registrations.
It deliberately sets `launch_ready: false` and initializes all qualification as `unverified`.

| Coverage | Existing execution path | Evidence/gate |
| --- | --- | --- |
| Plan 24 setup/recycle and prior pilot workloads | All Plan 31 M0 rows, unchanged and full length | Setup stage coverage, recycle timelines, real model/cold-start/soak evidence |
| Plan 25 D6/L2 | M0 bootstrap/readback and `m0-admission` | Explicit connection budget, provider and every service readback, full timing coverage; hosted L2 pending |
| Plan 25 D4 | Retained as a named prerequisite-gated hosted validation | Local admission index, frozen wakeup setting and hosted load/renewal proof; not silently marked covered by L2 |
| Plan 28 private/public delivery | Existing `cpu-product-load` dispatch window | Includes `prepared-delivery` and `public-prepared-delivery`; new CLI upload receipts, public-source allowlist and native raw-receipt closeout |
| Plan 28 fresh-worker copy reuse | Native row `pre-m0-copy-reuse` selects `delivery-copy-reuse` | Separate CPU Nebius copy-placement packet, `plan28_copy_reuse` bounds, exact copy/image, distinct allocations, release and two metered replies |
| Plan 28 paired/recycle/capacity/soak/fault cases | Existing bounded Plan 28 dispatch windows | Their original exact schedules, quotas, client/raw controls and closeout stay mandatory |
| Plan 27 hardening | Named blocked prerequisite gate | Fresh inventory/sign-in, approved scoped IAM/egress diff, no-public-IP/no-ingress, allow/deny and stale-epoch evidence; not an executable security claim yet |
| Costs and inventory | Named open prerequisite gate | Scoped full-lifetime resources, successful session-minutes and invoice reconciliation; not inferred from timing |
| SDK, media, browser and paid API tests | Existing rows 3–16 in the paid-run backlog | Their own runtime/API keys, fixtures, approvals and human checks remain explicit |
| Managed remote build | Native `pre-m0-remote-builds` selects `remote-build` | Frozen service/AMI/network, Docker-free weighted release, useful output, disconnect/replay, failure/cancel/lost-worker and complete scoped cleanup |
| Remote-build AMI preparation | Offline `remote_build_prepare.py`; actual bake held | Immutable binaries/recipe/kernel/package pins, private Packer recipe, ingredient manifest and later provider/boot evidence |
| Remote-build real-model delivery | Native `pre-m0-remote-build-gpu` selects `remote-build-gpu` | Existing real-device/model preflight, separate CPU build, exact weights/image/revision, 128 generated events, usage and release; requires reviewed CPU fault evidence |
| Independent developer journey | Named prerequisite gate | Existing pilot and human proof requirements |

Public delivery stays in the existing CPU product bootstrap that enables its source allowlist.
The fresh-worker CPU copy fixture cannot use the GPU-only M0 catalog. These are separate
topology-bound windows under the same release/campaign bookkeeping, not one oversized invocation.
No M0 workload or duration is changed and there is no automatic rerun loop.

The [AMI/GPU preparation contract](plan29-bake-gpu-preparation-20261210.md) records the held
bake and CPU-then-GPU review order. Neither preparation nor a passing CPU row establishes
real-model GPU qualification. Real bake inputs and hosted service setup remain prerequisites.

Remote builds use the separate bounded CPU build pool and the same suite/receipt index. Its
new source/guest/network pins and setup requirements are described in the
[remote-build verification record](plan29-remote-build-20261210.md). The runner refuses another
live build configuration or extra security-group permissions. No AMI bake, hosted setup or
paid validation was executed as part of this wiring.

Native receipts can be indexed after the future authorized run:

```sh
infra/validation/.venv/bin/python infra/localstack/paid_validation.py \
  --result delivery-copy-reuse /path/to/result.json \
  --out /tmp/sema-paid-validation-status.json
```

Receipt workload selection must exactly match its group and include run/plan identity. Missing,
failed or skipped workloads remain incomplete. Even an all-complete native result becomes only
`executed_pending_evidence_review`: it does not promote hosted qualification or launch readiness.
Use existing native/Plan 28 closeout to verify source pins, raw files, usage, release, inventory
and domain assertions. The index hashes each joined result and preserves all absent groups.

This wiring does **not** mean every older plan is built: admission-function/grant redesign,
table maintenance, checkpoint go/no-go, capacity fallback, complete warm-hit economics and
invoice collection remain unbuilt or deferred. Hardening remains blocked on live prerequisites.
See [the full backlog](../context/PAID_RUN_BACKLOG.md) and
[hardening preparation](plan27-hardening-preparation-20261210.md).
