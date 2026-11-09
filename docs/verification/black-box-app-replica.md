# Black-box app replica — B2 local evidence, 2026-11-07

Implemented the next selected path from plan 11: an app spec drives a standalone
agent-owned replica, without a model package, model name, engine-specific command
construction or integrated-tier protocol.

## Delivered behavior

- `pkg/agent/app_replica.go` validates the app, binds an operator-selected loopback
  host port, and requires exactly the allocated GPU count. Actual device class
  allocation remains the operator's responsibility. CPU development commands
  require an explicit flag and refuse GPU apps.
- Normal execution uses Docker create/start with an immutable image, argument-array
  entrypoint/command, explicit container env, allocated GPU IDs and an ownership
  label. A stopped container is created before the supervisor records an idle
  baseline; container creation honors the spec's startup timeout.
- Recycle uses the existing supervisor's process-group shutdown, confirmed Docker
  stop (not just Docker client exit), GPU-baseline wait and healthy restart.
  `reuse` checks process liveness and health without restarting. Failure leaves
  the replica unavailable. Admission must drain shared replicas before restart.
- Shutdown stops, checks device release and removes the owned container. Confirmed
  IDs survive renames; an ambiguous create is reconciled by unique name and label.
  Failed cleanup returns an error, retains ownership and permits another Close.
- The shared supervisor now supports explicit CPU-only launches, refuses incomplete
  GPU baselines, kills remaining process-group descendants after the leader exits,
  and retains uncertain external-runtime cleanup separately from retired process
  identity. It will not start again while that cleanup is pending.
- `cmd/sema-app` validates/runs a spec and offers authenticated loopback `/status`
  and `/recycle`. Signal shutdown cleans up the replica. The management credential
  comes only from process environment. This is a standalone execution entry point;
  existing integrated-tier agent RPCs are unchanged.

The CPU fixture and digest-pinned spec live in `apps/echo/` and
`apps/examples/echo.json`. Its Python source is embedded in the command array;
there is no model-specific platform code or source mount. The cached Python image
reported digest `cce12316475d7d56d605f76e1d811d0dc4e7227f2d4afd29951521264f504ff8`.
See [run instructions](../../apps/echo/README.md).

## Observed local proof

`TestAppReplicaDockerLifecycle` passed against the real local Docker daemon:

1. Create/start the pinned CPU echo container from the spec and reach health.
2. Exchange opaque text and binary WebSocket payloads directly with the replica.
3. Recycle and verify that the instance identity changes; echo still works.
4. Close twice, refuse another start/recycle, confirm the endpoint is gone and
   Docker lists no container with the owned replica label.

The CPU command test proves restart and reuse policies separately. Refusal checks
cover invalid allocations, unconfirmed runtime stop, retaining pending cleanup,
no readiness on failure, and incomplete GPU baselines. Control-command tests cover
authentication, release failure, unsafe management configuration and signal-style
cancellation cleanup.

Verification passed:

- `go test -race ./...`
- `go vet ./...`
- `SEMA_TEST_DOCKER=1 go test -race ./pkg/agent ./cmd/sema-app -count=1`

The affected suite was repeated after the final cleanup and startup-timeout edits.
The whole-suite checks include the existing integrated-tier packages. The Docker
case is opt-in; an ordinary suite skips it rather than reporting container proof.
Loopback/process/Docker checks used approved local execution access. No GPU,
cloud launch, allocation, authorization claim or spend occurred; cumulative
reserved compute remains $150.143333 (not billed spend).

## Remaining boundary

This completes B2's CPU run/serve/recycle/reap criterion. It does not prove GPU
container release; the GPU sampler path remains locally simulated and needs an
explicitly authorized hardware run. It also does not complete B3: this echo proof
connects directly to the replica. Control-plane admission, connection pinning,
capacity enforcement, timeouts, session-minutes and automatic session-end recycle
are next. The operator management recycle requires drained traffic. Warm pools
and scaling remain B4; Qwen and a second serving stack remain B5. MiniCPM-o Gate A
and engine changes remain paused.
