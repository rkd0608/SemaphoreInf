# Local PID 1 opt-out verification (cold-start track)

On 2026-11-14 the app spec gained an opt-out from the platform init process, verified locally on
macOS (Docker 29.5.3). No cloud resource was used.

## Why

Since the recycle fix ([local-cold-start-ledger.md](local-cold-start-ledger.md#recycle-stop-time-investigated-and-fixed-2026-11-14)),
every app container runs under `--init`. That stops a server that ignores `SIGTERM` in about
0.2 s instead of the 5 s grace. Images that run their own init system must be PID 1: s6-overlay
v3, for example, refuses to start otherwise. Without an opt-out, those customers could not run
at all. The user left the choice to the agent; the agent chose to add the opt-out with the init
process kept as the default.

## Contract

- Optional section `"process": {"pid1": true}` ([spec](../../pkg/appspec/process.go)). `true` is
  the only accepted value. `false`, `{}`, unknown fields, wrong types and `null` are refused, so
  a spec has exactly one spelling of each behavior. Without the section, the canonical JSON and
  digest are unchanged; the shipped example digests stay pinned in `TestWebRTCSectionPreservesExistingDigests`.
- With it, the agent creates the container without `--init`
  ([`createContainer`](../../pkg/agent/app_replica.go)). The stop grace stays 5 s, so such an
  app must exit on `SIGTERM` or each recycle waits the full grace. [The quickstart](../quickstart.md)
  says so.

## Evidence

| Check | Result |
| --- | --- |
| `TestProcessSectionBindsTheDigestOnlyWhenPresent`, `TestProcessSectionValidation` (failed to compile first) | pass |
| `TestAppReplicaDockerPID1OptOut` on real Docker: without the section the app is not PID 1 and the container has an init; with it the app's own PID is 1 and there is no init; in both, an app that handles `SIGTERM` recycles under the grace and the replacement keeps the same property | pass (job `pid1-docker-3`) |
| `TestAppReplicaDockerRecycleDoesNotWaitOutTheStopGrace` (default init; recycle 0.58 s) | pass |
| Mutations: opt-out ignored; init dropped for every app; `pid1: false` accepted | caught (jobs `pid1-mut-1` to `-3`) |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent | pass (job `pid1-full-race-1`, cleanup confirmed) |

## Limits

- A PID 1 app that ignores `SIGTERM` pays the 5 s grace on every recycle, by design. No
  configurable stop signal or grace exists.
- Zombie reaping is the app's own responsibility when it opts out.
- No real s6-overlay image was run; the fixture is a Python server that checks its own PID.
