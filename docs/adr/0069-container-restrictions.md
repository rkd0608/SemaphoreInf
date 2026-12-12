# ADR-069: Customer container restrictions (CORE-02c, container part)

- **Status:** Accepted 2026-11-15. The user asked for the option that makes most sense for
  this system, weighed against the alternatives ("Pick the option which makes most sense").

## Options weighed

| | Strict by default, with opt-outs | Compatible by default, isolated underneath, strict opt-in |
|---|---|---|
| Customer experience | Common model images (Moshi through `uv run`, vLLM with home-directory caches) fail on first deploy until the spec declares exceptions | Images run as built, as on Modal |
| Fit with ADR-056 | Adds image requirements to the base tier, which promises none | Keeps the base tier's no-requirements promise |
| Where the tenant boundary is | Container hardening carries more weight | A disposable VM per replica, one organization per VM (plan 17); the container profile is defense in depth |
| Persistence of anything written | Read-only root | Writable root, replaced by a fresh container at every recycle |
| Risk | Smaller surface inside the VM | Larger surface inside the customer's own VM; root inside the container is unprivileged on the host only once user-namespace remapping is on |

Modal runs registry images as built (root, writable filesystem) and puts its isolation
underneath them, in gVisor. Reactor's container rules could not be confirmed from its public
documentation.

## Decision

**Compatible by default, isolated underneath, strict opt-in.**

1. **Always applied:**
   - no privilege escalation (`no-new-privileges`);
   - Docker's built-in seccomp profile, verified never unconfined;
   - the riskier Docker default capabilities removed: `NET_RAW`, `MKNOD`, `AUDIT_WRITE`,
     `SETFCAP`, `SYS_CHROOT`;
   - CPU, memory (no swap), process and shared-memory limits sized from the Docker host and
     the worker's slots, overridable by the operator;
   - no host network, PID, IPC, UTS or user namespace, no engine socket, no devices beyond the
     assigned GPUs, no privileged mode, and no mounts beyond the read-only artifact bundle and
     the runtime-secret volume.

   After every create, the agent inspects the container and refuses to start one that breaks
   any of these.
2. **The image's own user**, unless the spec declares `process.user` (numeric `UID[:GID]`).
   The effective user is part of the verified profile.
3. **Strict opt-in** (`process.strict: true`):
   - non-root `65532:65532` unless `process.user` says otherwise;
   - read-only root with a size-bounded `/tmp` scratch;
   - every capability dropped.

   Specs without a `process` section keep their digest.
4. **Worker host (slice 2):**
   - Docker user-namespace remapping in the worker image, so container root is an
     unprivileged host user, with an agent preflight that refuses to serve without it when
     required;
   - a writable-layer disk bound where the storage driver supports it.

   Docker Desktop cannot exercise remapping, so it is proven on the hosted CPU run and, with
   GPUs, in the canary.

## Consequences

- Off-the-shelf images keep working; a startup failure caused by a limit shows in diagnostics
  (OPS-03).
- A bounded writable layer is only possible where the driver supports it. Otherwise the VM's
  own volume bounds what one tenant can fill.
- The GPU part of CORE-02c (CDI device exposure, device identity, idle baseline) is separate
  work (plan 18 STAGE, GPU worker pieces).

## GPU assignment inspection, 2026-12-12

The reusable shared-host prerequisite now checks Docker's effective GPU device request before
starting an application container. Only its allocated IDs are accepted; all-device counts,
additional requests, unapproved driver/options and broader visibility refuse. The runtime owns
`NVIDIA_VISIBLE_DEVICES`, setting it to the allocation IDs or `void` for CPU regardless of image
defaults or a customer environment override. Other image/process/container restrictions remain.
Local Docker metadata and CPU fixture checks are recorded in the
[shared-host checkpoint](../verification/shared-host-authority-20261212.md); actual multi-device
execution, disk/egress isolation and GPU/sandbox qualification remain open.
