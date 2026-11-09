# CPU echo app

This fixture serves `/health`, an instance ID at `/instance`, and an opaque text or
binary WebSocket echo at `/echo`. It also echoes bounded HTTP POST bodies at `/echo`.
It is a weights-free development fixture, not a model or a production media server.

The app spec in `../examples/echo.json` embeds this source as a command argument so
Docker needs no source mount or per-app platform integration. Its Python image is
pinned to the digest inspected from the local Docker image cache. The lifecycle test
checks that the embedded source matches `server.py`.

From the repository root, validate and run:

```sh
go run ./cmd/sema-app validate --spec apps/examples/echo.json
export SEMA_APP_CONTROL_TOKEN="$(openssl rand -hex 32)"
go run ./cmd/sema-app serve --spec apps/examples/echo.json
```

Docker must be available. The app listens through `127.0.0.1:8765`; management is
on `127.0.0.1:8097`. The management token stays in process environment. A GPU app
also needs operator-allocated `--gpus` IDs matching the declared count; allocation
of the requested hardware class remains the operator's responsibility.

```sh
curl --fail http://127.0.0.1:8765/instance
curl --fail -H "Authorization: Bearer $SEMA_APP_CONTROL_TOKEN" http://127.0.0.1:8097/status
curl --fail -X POST -H "Authorization: Bearer $SEMA_APP_CONTROL_TOKEN" http://127.0.0.1:8097/recycle
```

The instance changes after a successful restart. Stop the command with Ctrl-C;
shutdown stops and removes its owned container. Management recycle is an operator
operation: drain active traffic before using it. The admitted gateway path and its
automatic session-end recycling are B3, not delivered by this standalone runner.

For explicit local CPU command development, use `--dev-command`; the host port must
match the spec's port and the declared executable must be on PATH. This mode runs
the declared command directly, does not use its image, and refuses GPU apps. It is
not a container-isolation or GPU proof.

Run the real container lifecycle check:

```sh
SEMA_TEST_DOCKER=1 go test -race ./pkg/agent -run '^TestAppReplicaDockerLifecycle$' -count=1 -v
```

The test owns one uniquely labelled `sema-app-*` container, checks text and binary
WebSocket echo, restart freshness, shutdown, and absence from Docker afterward.

## Admitted gateway

To run the B3 local gateway rather than connecting directly to the replica:

```sh
export SEMA_APP_CONTROL_TOKEN="$(openssl rand -hex 32)"
export SEMA_APP_SESSION_TOKEN="$(openssl rand -hex 32)"
go run ./cmd/sema-app gateway --spec apps/examples/echo.json --tenant local-demo --usage-log /tmp/semaphore-echo-usage.jsonl
```

Connect a WebSocket client to `ws://127.0.0.1:8080/v1/apps/echo/sessions` with
`Authorization: Bearer <SEMA_APP_SESSION_TOKEN>`. Text and binary application
messages are echoed unchanged. Capacity is enforced at the gateway. Closing the
session automatically recycles the replica; a new session gets a fresh instance.
Management `/recycle` refuses while an admitted session is active.

```sh
curl --fail -H "Authorization: Bearer $SEMA_APP_CONTROL_TOKEN" http://127.0.0.1:8097/usage
```

`/usage` reports session-minutes by tenant/app and held, queued, draining and failed
counts. The session token cannot access management. The journal has one writer;
reuse it sequentially to retain completed-session totals. Stop with Ctrl-C to
close active WebSockets and clean up the replica. This local command runs one
in-memory authority; do not run another authority over the same replica. In-flight
sessions are not recovered after a process crash. HTTP-stream/WebRTC gateway modes and durable multi-node ownership remain future work.

The gateway's actual Docker proof is available as:

```sh
SEMA_TEST_DOCKER=1 go test -race ./pkg/appcontrol -run '^TestAdmittedAppGatewayEchoLifecycle/docker$' -count=1 -v
```

## Warm pools and scaling

The container gateway now honors `scaling.min_warm` and `scaling.max_replicas`.
The shipped echo spec warms one container before serving, grows to two on queued
session demand, and removes idle surplus after one minute. To watch idle removal
sooner, add `--scale-down-after 10s` to the gateway command.

`--host-port` is the first published replica port (default: the app port); the pool
uses consecutive ports up to `max_replicas`. Keep this whole range available and
separate from the gateway/control listeners. Container-internal ports and commands
remain unchanged. `/usage` shows `owned_replicas`, `ready_replicas`,
`starting_replicas` and `removing_replicas`. Active sessions remain pinned while
other replicas scale down. A failed start, cleanup, release or metering operation
is retained and pauses scaling for explicit reconciliation.

A zero-warm spec starts a container only after demand, then can return to zero.
The default two-second session queue may expire before a cold image/model is ready;
startup still completes within the owned startup deadline for later requests.
For CPU `--dev-command` gateway mode, set `max_replicas` to one: direct processes
cannot provide the containers' independent port mapping.

The actual two-container pool proof is:

```sh
SEMA_TEST_DOCKER=1 go test -race ./pkg/appcontrol -run '^TestDockerWarmPoolScalesAndPreservesPinnedSession$' -count=1 -v
```

## Entry inside an already-owned container

`contained-gateway` is for a trusted outer launcher that has already created and
verified the app's image. It runs the same admitted gateway and supervisor inside
that image, without invoking Docker there. It requires a launcher receipt binding
run/container IDs, image and the canonical validated spec digest, and requires
`max_replicas=1`. The receipt is an operator assertion, not self-attestation.

The supervisor owns process stop/restart and GPU-baseline checks; the outer
launcher still owns container termination. This single-container entry starts the
app immediately and does not provide provider-level pool scaling. It cannot use
`--dev-command` or remap the app's internal port.

The local proof builds the entry binary, verifies the cached pinned CPU image,
checks two sessions/recycles, stops the inner app, then removes the outer container:

```sh
python3 infra/validation/app_entry_local.py --output /tmp/cpu-container-entry.json
```

The proof changes only the echo spec's pool bound to one for this entry path.
It uses no GPU or provider API. See [evidence and limits](../../docs/verification/container-entry-preparation.md).
