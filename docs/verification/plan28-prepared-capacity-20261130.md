# Plan 28: prepared CPU lifecycle collector rehearsal

**Prepared CPU gate passed, 2026-11-30 ET.** Operator run `IArW0z` exited 0.
The versioned MinIO storage probe and real compiled Docker worker/gateway/recycle
fixture passed. All 800 then-current source identities matched. The selected gate
passed 98 Go cases, 56 loadtest cases and 95 Python checks; the optional external
echo check was skipped. The settled session retained generation 1, epoch 4 after
the replica advanced to generation 2. The readiness join was unambiguous within
the fixture's declared clock bounds. `warm_hit_rate` remains null.

Independent cleanup checked one allocation and one worker PID with no remaining
owned resources; PostgreSQL and MinIO stopped and the harness job settled. Results:
`/tmp/sema-public-import-verification.IArW0z`. Runtime pins, evidence hashes and
join details are retained in the [source/check record](plan28-prepared-capacity-20261130.json).
This proves the selected CPU path, not GPU latency, the capacity matrix or hosted
economics. The earlier preparation and failed storage attempt are retained below.

**Later attempt and disk recovery, 2026-11-30 ET.** Run `Vesynn` exited 1 before
starting a worker: MinIO's initial object write returned HTTP 507
`XMinioStorageFull`. Sources matched, PostgreSQL/MinIO stopped, no worker allocation
was started and the job settled. About 2 GiB was free on the host filesystem.

The user authorized disk pruning. Native copy-on-write consolidation of 40 byte-identical
artifact copies plus deletion of three stopped private test databases increased available
space by **8.83 GiB**, from 2.14 to 10.98 GiB at measurement. Every artifact path remains;
all replaced files passed full SHA-256, mode and modification-time verification. Logs,
source/runtime pins, source code, model bytes, Terraform/kept-stack state and the active
Go cache remain. [Cleanup record](disk-prune-20261130.json).

The runner now checks scratch headroom before starting services and runs the existing
small versioned MinIO write/read test before building the worker CLI. Its conservative
headroom policy is max(2 GiB, 1% of filesystem size + 1 GiB); the actual object write is
the authoritative storage check. `SEMA_VERIFY_SCRATCH_ROOT` can select another existing,
writable absolute directory without whitespace or URL metacharacters. No storage guard
was disabled. Headroom, syntax/lint and **95 selected Python checks** pass locally;
the full prepared-worker retry subsequently passed as recorded above.

2026-11-30 ET. The prior operator gate `ojvtVk` passed the actual PostgreSQL
collector test, 98 selected Go cases, 56 transport-load cases and 89 Python checks.
The 579 source identities matched at review, PostgreSQL stopped and the job settled.
[Recorded result](plan28-capacity-collector-20261130.md).

The rehearsal was run by the operator because this chat receives `permission denied`
from the Docker socket. The preparation checks below preceded that executed result.

## Bounded path

Reuse `TestPgHostedArtifactUploadOnMinIO` and its existing compiled prepared-worker
bootstrap. It uses a disposable local PostgreSQL/MinIO pair, a fake provider identity,
the exact cached CPU echo image, epoch-bound preparation/ingress, a real Docker
container, the durable gateway and one granted WebSocket echo session. It retains
the existing artifact, secret-mount, isolation, fenced-rejoin and cleanup checks.
No cloud provider API or GPU is selected.

The new opt-in collector hook:

1. Records the allocation before starting its worker and the PID after startup.
2. Waits for gateway readiness, then captures the operator snapshot through the real
   HTTP endpoint using the Python capture client.
3. Runs the existing granted echo session and records its actual client request,
   admission-response and close times.
4. Waits for settlement, a fresh app process and generation `N+1` to become admittable.
5. Captures a second snapshot and executes the Python join. It requires the settled
   session to retain generation `N`, its exact worker epoch/replica/allocation, a
   pre-load ready-idle replica, and an unambiguous ready-before-request result.

The deliberate 50 ms separation after the pre-snapshot is a positive clock/lineage
fixture, not a latency benchmark or service default. The fixture declares a 100 ppm
drift bound, three-minute sample distance and 10 ms wall/monotonic discrepancy bound;
these are explicit test inputs, not certified deployment clock behavior.

`warm_hit_rate` must remain null. This path still does not establish continuous
slot/lease eligibility or complete cost-versus-wait curves. It does not execute the
12 candidate capacity arms or select a spare policy.

## Runner and cleanup

The existing verification wrapper has an explicit `SEMA_VERIFY_PREPARED_CPU=1` mode.
Its default remains the previously used SQL/transport gate. The prepared mode first
requires a reachable local Docker daemon, the local MinIO binary and the already
cached digest-pinned image from the checked-in image proof. It does not pull images.

After registering its local job, it starts only private loopback services, builds a
fresh CLI in its results directory and runs the prepared-worker fixture. MinIO uses
disposable process-only credentials; the wrapper does not load cloud credentials.
It retains the CLI/MinIO/image pins, before/after samples, join input/output, tests
and source inventory. Sources now include the full Go package/command trees, module
pins, embedded browser clients, fixture image proof and runner/helper inputs.

On exit it stops its PostgreSQL and MinIO processes and independently checks the
recorded worker PIDs and allocation-labelled Docker containers, volumes and networks.
It never prunes or deletes unrelated Docker resources. Unreadable cleanup state or
leftovers keep the harness job registered. Test-resource cleanup does not authorize
teardown of a kept benchmark stack or provider resources.

The wrapper requires captured join evidence as well as passing tests. A skipped
worker path cannot silently pass as an executed rehearsal. `collector-rehearsal.json`
records the observed join, and `worker-cleanup.json` records the independent cleanup.
The individual sample directory is `prepared-capacity-*` inside the results directory.

## Earlier local preparation checks and reproduction command

The API package compiles with the hook, its existing in-process capacity API check
passes under race detection, and vet passes. The MinIO/Docker case skips without its
runtime inputs here. The selected Python gate passes **94 checks**, including new
oracles that refuse a live PID, a remaining container, an unreadable Docker API,
unregistered allocation, missing execution evidence or a replica that never advanced
to the next generation. Ruff, shell syntax and diff whitespace checks pass.
[Source/check record](plan28-prepared-capacity-20261130.json).

Run from a normal terminal with Docker running and the existing CPU fixture image
cached:

```sh
cd /Users/rakshitdwivedi/SemaphoreInf
SEMA_VERIFY_PREPARED_CPU=1 \
  SEMA_VERIFY_GO_CACHE=/tmp/sema-public-import-verification.k87x54/go-cache \
  bash tools/verify_public_import_jobs.sh
```

The result remains pending until its `Results:` directory, actual collector output,
runtime/source pins and cleanup receipts are reviewed. After it passes, integrate
the collected observations with the full cost inventory and combined campaign manifest.
Exact-diff review, fresh hosted worker bake, runtime/rate estimate and fresh paid
authorization remain requirements before the paid campaign. No such run occurred here.
