# S2 evidence: durable, crash-safe control plane (2026-11-08)

- **Task:** plan 12 S2. **Design:** [ADR-057](../adr/0057-durable-app-directory.md).
- **Spend:** CPU only, no provider. **Result: PASS.**

## What was built

- **Schema:** [0004_app_directory.sql](../../infra/migrations/0004_app_directory.sql) adds members
  (with epochs and leases), replicas, sessions and exactly-once usage. A database `CHECK` makes
  `held <= capacity` impossible to break.
- **Store:** `pkg/directory/appdir` (store, settle, replicas, sessions). It lives inside the
  directory boundary, the only code allowed to touch authority tables (ADR-001, enforced by
  depguard). Responsibilities:
  - Join and renew with epoch fencing;
  - transactional admission (`FOR UPDATE SKIP LOCKED`);
  - exactly-once release;
  - sweeps that end sessions as `gateway_lost` or `replica_lost`, billed to the member's last
    confirmed renewal;
  - rejoin that settles whatever the previous incarnation held.
- **Agent loop** (`appdir.RunAgent`):
  - joins with a new epoch;
  - reaps every container labelled `semaphore.agent=<id>` before it allocates;
  - keeps a fixed number of replicas;
  - recycles drained replicas and replaces failed ones;
  - fences itself when its lease lapses, then rejoins.
- **Gateway authority** (`appdir.Gateway`):
  - implements the existing proxy's authority interface;
  - closes sessions the directory ended (`replica_lost`);
  - when it cannot renew within the lease, closes all of its clients itself (`authority_lost`)
    and rejoins.
  - The proxy gained one optional hook, `AppSessionWatcher`, to report those reasons.
- **Commands:** `sema-app migrate | agent | durable-gateway | usage`. The DSN comes only from
  `SEMA_APP_DSN`, never argv. The in-memory `gateway` command is unchanged for development.

## Proof

Command, run against the dev Postgres 16 container, real Docker and the pinned echo image:

```
SEMA_S2_CHAOS=1 SEMA_TEST_PG=<dsn> go test -race -count=1 -v ./pkg/directory/appdir/
```

**Store tests** (6, against real Postgres in a private schema). All pass:
- epoch fencing of an earlier incarnation and of a lapsed lease;
- 40 concurrent admissions from 2 gateways onto capacity 3: exactly 3 admitted, with spec
  mismatch refused;
- exactly-once release, with recycle bumping the generation;
- an unstarted session is not billed;
- a lapsed gateway is swept once, and its stalled leftover process is fenced;
- a lapsed agent ends sessions as `replica_lost`, and that replica is never admitted to again;
- crash-rejoin settles what the previous incarnation held.

**Process chaos test.** Two `sema-app agent` processes, each with one Docker echo replica, run
with `durable-gateway` processes and a 3 s lease. Invariants are checked after every step:
- every started, ended session has exactly one usage row;
- no unstarted session is billed;
- `held` equals the number of open sessions;
- no open session sits on a lost replica.

| Scenario | Result |
|---|---|
| Normal session | Billed once (`closed`); the replica recycled to a new generation |
| 6 concurrent clients, 2 single-session replicas | Exactly 2 admitted |
| Gateway `kill -9` mid-session | Client closed. The restarted gateway's join settled it as `gateway_lost`, billed once; the touched replica recycled; a new session served |
| Agent `kill -9` mid-session | Client closed by the gateway (`replica_lost`) and billed once. During the outage a new session landed on the surviving agent. The killed agent's container outlived it, and the restarted agent reaped it before allocating; exactly 1 container remains |
| Postgres paused ~1.5 s (< lease) | Live session kept echoing. New admission refused. No member fenced; epochs unchanged |
| Postgres paused past the lease | Gateway closed its client (`authority_lost`); agents fenced and reaped. After resume the fleet recovered by itself, the session has exactly one usage row, and new sessions serve |
| Gateway stalled with `SIGSTOP` past the lease | A peer's sweep billed it once (`gateway_lost`). After `SIGCONT` the stalled process was fenced, could not bill again, rejoined and served |
| Clean shutdown | Zero labelled containers, zero open sessions |

The chaos test passed **3 times** (89.7–91.6 s each). The last run was under `-race` from the
final package location.

The first attempt failed in the test, not the platform. The survivor's echo replica was still
mid-restart (about 5 s) when the next step opened a session, and the queue waits 2 s. Steps now
wait until the fleet is fully settled.

Also passing:
- the full `go vet ./...` and `go test -race ./...`;
- golangci-lint is clean on all S2 files. About 24 older findings in B2–B4 files are logged in
  `TASKS.md` as out of scope.

## Limits (by design, not hidden)

- **Single host:** this is one machine with two agent processes. Coordination runs only through
  Postgres and network endpoints, but agents on separate hosts are not yet exercised.
- **Fixed replicas:** each agent runs a fixed number of replicas. Queue-driven scaling across
  nodes is S4.
- **Loopback only:** gateways bind loopback. Public ingress, TLS and per-tenant keys are S3.
- **Spec from a file:** the app registry and deploy API are S3.
- **Postgres itself is a single instance.** HA and failover of the database are not covered.
- **Sessions are not moved:** a session on a dead replica ends explicitly. Moving it is resume
  (Gate C, opt-in).
- **Billing on loss:** usage for lost sessions is billed to the last confirmed renewal (lease
  3 s here), so up to one lease interval of actual use can go unbilled. It is never
  double-billed.
