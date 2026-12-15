# Warm-host Linux rehearsal, 2026-12-14 ET

The first local Linux API/client/manager/runtime path in [Plan31 M3](../plan/31-scale-and-robustness.md#early-warm-host-comparison-user-decision-december14)
passes for a weights-free CPU echo application. Two successive allocations use one enrolled
host, fresh allocation identities and model processes, and authenticated cleanup before port
and resource reuse. This is local execution evidence, with a fixture host identity. It is not
provider, GPU, production isolation, model-start latency or economics qualification.

## Observed execution

The [runner](../../infra/localstack/qualification/shared_host.py) creates a disposable privileged
Linux Docker host beneath Docker Desktop. Its pinned DinD initialization delegates cgroups;
the nested daemon uses user-namespace remapping, overlay2 and only a Unix management socket.
It loads pinned Python and PostgreSQL fixtures, disconnects the host's external Docker network,
and copies only the compiled test, migrations and two public fixture files. It mounts no host
Docker socket, checkout, credential or model data. The desktop daemon configuration is unchanged.
The supervisor/test binary is Linux arm64; the pinned Python application/helper is linux/amd64
under local platform emulation. This run does not qualify native x86 worker performance.

The opt-in [Go rehearsal](../../cmd/sema-app/shared_worker_linux_test.go) uses real PostgreSQL,
API host enrollment, `HostClient`, `HostPoolProvider`, `sharedhost.Run` and
`sharedAllocationRuntime`. TLS OIDC discovery and the independent host verifier are local
fixtures. The app declares no artifact payload or secrets; object-storage access has a rejecting
transport. Existing hosted-API and image-verification gates remain enabled.

The successful run (`sema-warm-host-dqoyndwa`) observed:

- One nested daemon ID, host epoch1 and host-agent epoch1 throughout; no reenrollment or provider
  call between allocations. Assignment epochs advance1→2, with distinct allocation/container
  identities and fresh echo process IDs.
- Correct opaque HTTP echo through each allocation's own epoch-bound mTLS worker link. A retired
  allocation's start command is rejected while the replacement runs. No granted-session,
  WebSocket-session or metering claim is made by this probe.
- Each 1CPU/1GiB allocation reserves helper overhead. Docker inspection and actual cgroups agree:
  workload750m CPU (`cpu.max=75000 100000`),768MiB memory (`memory.max=805306368`),4096 PIDs,
  no swap allowance,192MiB shared memory and192MiB `/tmp` on a read-only root. UID mapping is
  `0 165536 65536`; CPU workloads request no GPU devices. This does not test writable-root quotas.
- Each workload joins its own internal network and bounded forwarder. The runtime's actual
  helper and network inspection gates pass. There is no external reachability or sibling attack
  oracle here; disconnecting the outer network is a containment measure, not egress qualification.
- Host-authenticated release completes before the next allocation. Label-selected containers,
  networks and volumes are absent, and the private per-allocation artifact directory is removed.
  Both allocations may then reuse ports24000/24001. Empty artifact-root cleanup is not proof of
  weight transfer, secret mounting, residual GPU cleanup or cache reuse.

The complete rehearsal passes in14.25s. That is the test's duration, not an application startup
comparison. Focused shared-manager/CLI race checks pass13 tests, and affected Go vet, Python
Ruff/format and diff-whitespace checks pass. The Linux binary, all668 selected source/migration
identities, raw reports, logs and retained failures are bound in the
[credential-free receipt](warm-host-linux-20261214.json).

## Failure found and corrected

The real path first refused `appdir agent: invalid config`: the shared runtime supplied
`NewExactReplica`, but `RunAgent` also requires a `NewReplica` callback. The shared runtime now
supplies a callback that explicitly refuses an unpinned replica. Its exact-image factory still
performs all execution; the generic agent validation and image gates are unchanged.

Retained attempts also record fixture/setup errors: hosted object storage initially used local
organization mode; the first4GiB scratch preflight refused; and directly invoking `dockerd`
skipped DinD's cgroup nesting initialization. The last error refused bounded helper startup with
`cannot enter cgroupv2 ... with domain controllers -- it is in threaded mode`. Using the pinned
entrypoint with explicit Unix-only daemon arguments fixes the setup, without removing limits.
All failed runs remain failed; all their resource registrations are settled. An initial cleanup
probe's case-sensitive absence check was also corrected after independent container/volume absence.

## Reproduction and next gate

From the owned checkout, run `python3 infra/localstack/qualification/shared_host.py` with the
real `CODEX_THREAD_ID`. It registers its local job, builds a safe test binary, retains logs on
failure, removes only its owner-labeled daemon/data volume, verifies absence and settles that
registration. It requires local privileged Docker access, registry access for the pinned public
fixtures and3GiB free scratch; it never launches paid resources. The privileged nested host is a
local qualification tool, not a customer sandbox.

Next: qualify one physical host's immutable bootstrap/profile and independent provider
identity/image/network observer, then wire it into production API startup. The reviewed first
comparison can use pre-provisioned capacity; automatic acquisition is not a prerequisite.
Actual GPU/CDI/process-baseline release, host/agent restart, sibling/resource and artifact/secret
payload tests remain. Prepare matched fresh-VM/warm-host cache cohorts and useful model output,
then freeze exact sources/configuration/costs for review and fresh paid approval. Admission
Go/function equivalence, paired L1, Linux F4 and hosted recovery gates remain separately open.

No cloud/GPU operation, credential change, Git publication or new paid authorization occurred.
