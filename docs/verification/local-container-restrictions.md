# CORE-02c, container part: customer container restrictions (local)

On 2026-11-15 the container part of CORE-02c ([ADR-069](../adr/0069-container-restrictions.md))
passed locally on macOS (Docker 29.5.3 with the containerd image store, cgroup v2, PostgreSQL
17.11, MinIO), on top of `28bd293` with the uncommitted OPS-04, OPS-03 and OPS-01 work in the
tree. No cloud resource was used.

## Decision recap

Compatible by default, isolated underneath, strict opt-in. The user asked for the option that
makes most sense after weighing both; ADR-069 records the comparison and why.

## What is built

- **Launch profile** ([container_profile.go](../../pkg/agent/container_profile.go)). Every app
  container gets:
  - `no-new-privileges`;
  - Docker's built-in seccomp profile (verified never `unconfined`);
  - `NET_RAW`, `MKNOD`, `AUDIT_WRITE`, `SETFCAP` and `SYS_CHROOT` dropped;
  - CPU, memory (no swap), process and shared-memory limits.

  The user is the image's own unless the spec declares one.
- **Verification before start.** After every create, the agent inspects the container and
  refuses to start one that is privileged, shares a host or another container's namespace, has
  devices, added or kept capabilities, escalation allowed, an unconfined seccomp or AppArmor
  profile, the wrong limits or user, the engine socket, an unexpected mount or a writable bind
  mount. A container that breaks the profile is never started, and `Close` removes it.
- **Spec** ([process.go](../../pkg/appspec/process.go)):
  - `process.user` declares an explicit numeric `UID[:GID]`, root included;
  - `process.strict: true` opts in to a non-root `65532:65532` (unless a user is declared), a
    read-only root with a size-bounded `/tmp`, and every capability dropped.

  A spec without the section, or with only `pid1`, keeps its digest (pinned in a test).
- **Limits per worker slot** ([container_limits.go](../../cmd/sema-app/container_limits.go)).
  - Sized from the Docker host (`docker info`) after a reserve of 0.25 CPU and 512 MiB for the
    agent, divided by slots.
  - 4096 processes; shared memory a quarter of memory, at most 16 GiB; strict scratch 1 GiB.
  - Overridable with `--slot-cpus`, `--slot-memory-mb`, `--slot-pids`, `--slot-shm-mb` and
    `--slot-scratch-mb` on `agent` and `prepared-worker`. No value may exceed the host.
- **Worker host** ([provision.sh](../../infra/worker-ami/provision.sh),
  [launcher](../../pkg/provider/ec2prov/launcher.go)).
  - The worker image writes `"userns-remap": "default"` and `"no-new-privileges": true` before
    Docker first starts.
  - The image build fails unless the daemon reports user namespaces and container root maps to
    a non-root host UID.
  - EC2 workers always start with `--require-userns-remap`; such a worker refuses to serve,
    before enrolling, on a daemon without remapping.

## Evidence

| Check | Result |
|---|---|
| Spec: user and strict fields, refusals (names, empty parts, negative, above 2^32, three parts, `strict: false` alone), pid1-only digest unchanged | Pass; failed to compile first |
| Unit: launch flags for default, explicit user, strict and no-limit cases; verification refuses 22 distinct escapes and accepts the good, explicit-user and strict containers | Pass; failed to compile first |
| Real Docker: the echo app runs under limits; the live container verifies; its root is writable and its own user kept; a raw socket is refused (`NET_RAW` gone) | Pass (job `core02c-docker-2`) |
| Real Docker, strict: runs as UID 65532; a write to `/etc` refused; `/tmp` writable; a 32 MiB write past the 16 MiB scratch refused | Pass |
| Real Docker: a container created privileged (through a wrapper around the real `docker` binary) is refused before start and never reports ready | Pass (job `core02c-docker-3`) |
| Real Docker: every existing replica test (lifecycle, recycle from a fresh filesystem, stop grace, PID 1 opt-out, WebRTC ICE direct and egress-isolated) under the new profile | Pass (job `core02c-docker-3`); no test container left |
| Limits: derived values, dedicated-worker sizing and shared-memory cap, operator values, nine refusals; parsing `docker info` | Pass; failed to compile first |
| Worker image recipe: remapping, daemon-wide no escalation and both build-time checks present; valid `sh` | Pass; failed first |
| EC2 user data passes `--require-userns-remap` | Pass; failed first |
| `prepared-worker --require-userns-remap` on this Mac's Docker (no remapping) refuses before contacting the control plane | Pass |
| A real defect found by the real-Docker test | Docker 29 stores dropped capabilities as `CAP_NET_RAW`; the first verifier compared literally and refused every container. Names are now normalized, and a unit case covers the prefixed form |
| Mutation: kept capabilities not checked | Caught |
| Mutation: escalation not blocked | Caught |
| Mutation: created container never verified | Caught (`a privileged container was started`, job `core02c-mut-3`) |
| Mutation: worker preflight removed | Caught. The worker then failed later on an unrelated artifact-directory check, so the expected remapping refusal never appeared |
| Mutation: worker image without remapping | Caught |
| `golangci-lint` on the touched packages | One QF1002 in the new verifier, fixed; nothing else in changed code |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent | First run (job `core02c-full-race-1`): 23 packages passed. `pkg/agent` failed in `TestICEPublicationArguments`: its fake `docker` did not answer the new profile inspection (`unreadable container profile`). The fake now reports a compliant profile. `pkg/agent` and `cmd/sema-app` were then rerun on real Docker: pass (job `core02c-agent-rerun-1`) |

## Not covered, and why CORE-02c stays unchecked

- **User-namespace remapping on a real worker:** artifact and secret mounts, the egress
  forwarder and helper containers under remapping. Docker Desktop cannot run it; it is proven
  on the hosted CPU run (STAGE-03), and with GPUs in the canary.
- **A bounded writable layer:** `--storage-opt size` needs a driver with project quotas.
  The containerd snapshotter here has none, so it is not built. Until the hosted run sets that
  up on the worker image, the dedicated VM's own volume bounds what one tenant can fill.
- **The GPU part:** exact device through CDI, device identity at enrollment, idle baseline.
- **Contained mode** (`--container-receipt`, the earlier Modal path) is not given limits.
- **The worker image recipe change** alters its hash, so the EC2 run draft re-pins it at
  freeze, as already planned.
