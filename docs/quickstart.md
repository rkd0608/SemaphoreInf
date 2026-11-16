# Quickstart: run your realtime model on Semaphore

You bring a container that serves a long-lived WebSocket. You describe it in one JSON file.
Semaphore runs it on GPUs, gives every client session its own replica slot, restarts the model
cleanly between sessions if you ask, and meters session-minutes.

You never tell us what engine or architecture is inside. If your container serves WebSocket
sessions on a port, it can run here.

## Before you start

Your operator supplies the `sema-app` executable on your `PATH`, a deploy API URL, a gateway
URL, and a tenant key. The CLI does not install or start the platform. Run commands from the
project checkout if you use the example specs and Python example client below. The local CPU
onboarding shell supplies the executable and connection variables for you; it needs no GPU or
Modal credentials.

For a local build, follow the [CLI install and diagnostics instructions](verification/local-cli-release.md).

To create and run a new WebSocket project on your own Docker daemon, use
[the local WebSocket starter](verification/local-websocket-starter.md).

If your operator gave you a hosted organization, use [CLI browser sign-in](verification/local-hosted-identity.md#cli-browser-sign-in-2026-11-12)
for organization commands. The CPU example below uses the tenant key supplied by your operator.

## 1. Get a key

If your operator already configured `SEMA_API_URL`, `SEMA_API_KEY` and `SEMA_GATEWAY_URL` in your
shell, keep those values and go to the CPU example below. Otherwise set the actual values your
operator supplied; the following values are examples, not a running service:

Your API URL and tenant key:

```bash
export SEMA_API_URL=https://api.example-semaphore.dev
```

```bash
export SEMA_API_KEY=sk_your_key_here
```

Also set the gateway base URL (without an app path), for example:

```bash
export SEMA_GATEWAY_URL=wss://gateway.example-semaphore.dev
```

The key is shown once. Treat it like a password: it deploys your apps, and your clients use it
to open sessions.

## Try the CPU echo app first

This example needs a CPU agent provisioned by your operator and a local `python3` interpreter.
It does not need a GPU, a model download or a Python package install. From the checkout:

```bash
sema-app app deploy --spec apps/examples/echo.json
sema-app app status --name echo
sema-app app logs --name echo
```

Wait until `data.status.replicas.ready` is at least 1. Open one session:

```bash
python3 -m infra.validation.s3_echo_client
```

The example client uses `SEMA_GATEWAY_URL` and `SEMA_API_KEY`, exchanges exact text and binary
messages, prints the session ID and closes. A successful exchange prints `"status": "pass"`.
Because the example restarts after a session, wait for the app to be ready again before opening
the second session:

```bash
sema-app app status --name echo
python3 -m infra.validation.s3_echo_client
sema-app app usage
```

Allow a moment for the second close to be accounted for. Usage should show two sessions for
`echo`. Finish by deleting the app:

```bash
sema-app app delete --name echo
```

This completes the CPU example. The remaining sections show how to describe and deploy your own
model; running a GPU model requires separately provisioned, approved GPU capacity.

## 2. Describe your app

Create `my-model.json`:

```json
{
  "name": "my-model",
  "image": "ghcr.io/acme/my-model@sha256:<digest>",
  "command": ["python", "serve.py"],
  "port": 8000,
  "path": "/v1/realtime",
  "protocol": "websocket",
  "health": {"path": "/health", "startup_timeout_s": 900},
  "gpu": {"type": "H100", "count": 1},
  "sessions_per_replica": 1,
  "session": {"idle_timeout_s": 120, "max_duration_s": 7200},
  "recycle": "restart_after_session",
  "scaling": {"min_warm": 1, "max_replicas": 1}
}
```

| Field | Meaning |
|---|---|
| `name` | Lowercase name. It becomes your session URL. |
| `image` | Your container, pinned by `@sha256:` digest, so exactly what you tested runs. |
| `command` | What starts your server inside the container. |
| `port` | Where your server listens inside the container. |
| `path` | The WebSocket path on your server. |
| `health.path` | Returns HTTP 200 once your model is loaded. |
| `health.startup_timeout_s` | Allow for weight loading. Large models take minutes. |
| `gpu` | GPU type and count per replica. Use `"type": "", "count": 0` for CPU-only. |
| `sessions_per_replica` | How many concurrent sessions one replica can serve. We never exceed it. |
| `session.idle_timeout_s` | A session with no traffic either way ends after this. |
| `session.max_duration_s` | A session ends after this however active it is. |
| `recycle` | `restart_after_session` restarts your server after each session, so no state leaks between users. The GPU is checked back at idle before reuse. |
| `scaling.min_warm` | Replicas kept loaded and waiting. |
| `probe` (optional) | One WebSocket message (`send`, base64 in JSON) and the reply it must start with (`expect`), plus `timeout_s` of 1–60 and optional `"text": true`. On dedicated workers, a replica takes sessions only after this exchange succeeds. It runs once per server process, so pick a message that is safe to send before your first user. Leaving it out changes nothing. |
| `process` (optional) | We start your server under a tiny init process, so it stops promptly on recycle even if it ignores `SIGTERM`. If your image must be PID 1 itself (for example it runs its own init system, such as s6-overlay v3), set `"process": {"pid1": true}`. Your server then receives `SIGTERM` directly and must exit on it; otherwise each recycle waits the full 5-second stop grace. Leaving it out changes nothing. |

`apps/examples/echo.json` (CPU) and `apps/examples/qwen3_omni.json` (2×H100) are working
examples.

**If your engine downloads its own weights:** point it at an exact, pinned local path baked into
your image or cache. Do not give it a model name to resolve at start, because an engine can
re-resolve a different version than the one you tested. (We learned this onboarding Qwen3-Omni.)

## 3. Deploy

```bash
sema-app app deploy --spec my-model.json
```

The response shows your app's `version` and `session_path`. Deploying again with a changed spec
creates a new version. Replicas move to it as their current sessions end; live sessions are
never cut.

**Private image?** Put the registry token in `SEMA_REGISTRY_TOKEN` and add
`--registry-server ghcr.io --registry-user <user>`. The token is encrypted at rest, used only for
the pull, and never shown back.

## 4. Watch it come up

```bash
sema-app app status --name my-model
```

`replicas.ready` counts loaded replicas that are accepting sessions.

For an organization app, add the organization ID.

```bash
sema-app app status --org "$SEMA_ORG" --name my-model
```

`data.available_slots` counts slots that can take a new session. `data.runtime` shows
the active and desired revisions, preparation and probe state, recent failure codes,
and how many worker allocations are still pending cleanup.

```bash
sema-app app logs --name my-model
```

This shows the recent output of each replica.

## 5. Connect a client

Open a WebSocket to `wss://<gateway>/v1/apps/my-model/sessions` with the header
`Authorization: Bearer <your key>`.
- Query parameters are passed to your server unchanged.
- From then on, bytes flow both ways untouched. We never read or change your protocol.
- The response header `X-Semaphore-Session-ID` identifies the session.

**From a browser**, which cannot set headers on a WebSocket, have your backend mint a one-use
session grant and pass it as a subprotocol element:

```js
new WebSocket(url, ["sema-grant." + grant, "your-protocol.v1"]);
```

- Your server sees only `your-protocol.v1`. It never sees the grant, your key or the browser's
  Origin. Subprotocols starting with `sema-` are reserved, in any letter case.
- If your server selects no subprotocol, the gateway selects the `sema-grant.` element, because
  browsers reject an answer with none. Treat that value as "no app protocol".
- The page must be served from the gateway's own origin or one listed with
  `--allowed-origins https://app.example.com` on the gateway.
- Use exactly one credential. A request with both a bearer header and a grant element, a
  credential in the query string, or a `session_grant`, `sema_grant` or `access_token` query
  parameter is refused before any replica is reserved.

**Closing.** A close code and reason sent by either side reach the other side unchanged.
When the platform ends a session, the client receives a close frame with the reason:

| Code | Reason | Meaning |
| --- | --- | --- |
| 1000 | `ended_by_org` | The organization ended the session. |
| 1008 | `idle_timeout`, `max_duration` | A session limit was reached. |
| 1001 | `gateway_shutdown` | The gateway is restarting. Reconnect. |
| 1014 | `upstream_disconnected` | Your server's connection was lost without a close frame. |
| 1011 | other reasons | The session authority ended the session. |

Your server receives 1001 with the same reason when the platform ends a session, or 1001
`client_disconnected` if the client vanishes without a close frame. A message larger than
16 MiB is refused with 1009. Admission, the dial to your server and the connected receipt must
finish within 15 seconds.

**If no replica is free**, the gateway waits briefly. It then refuses with HTTP 503 and
`Retry-After`. It never puts two sessions into one slot.

For organization apps, use `sema-app session grant --org "$ORG" --app my-model --output json`
from your backend with an app-bound `sessions:mint` service key. The grant can authenticate
either the WebSocket handshake or a WebRTC admission request. The [reference clients](../apps/clients/README.md)
show a WebSocket echo exchange and how to admit a browser, attach signaling and decode WebRTC
video. A fresh connection creates a new session and reports state loss when replacing one.

An organization owner, admin or app-scoped `sessions:end` service key can end a session using
its ID. Use the WebSocket response header or the WebRTC admission response to get the ID.

```bash
sema-app session end --org "$ORG" --app my-model --session "$SESSION_ID" --wait 40s --output json
```

With `--wait`, the command returns the final receipt after usage settlement and any TURN
revocation. With the default immediate response, `data.phase` can be `ending`. Repeat the
command with the same session ID to read its current phase. A timed-out wait can be retried.
The CLI uses exit 2 for usage errors, 3 for authorization, 4 for retryable capacity, 5 for
wait timeouts, 130 for interruption and 1 for other failures. An explicit failed deployment
status still returns its JSON receipt and exits 1. Keep grants and service-key results private.

## 6. See usage

```bash
sema-app app usage
```

This shows sessions and session-minutes per app. A session is metered from the moment both sides
are connected until it ends.

For load and per-session usage reconciliation, see [profiled WebSocket and WebRTC load](verification/local-profiled-load.md).

**If our infrastructure fails mid-session**, the session ends explicitly and you are billed only
up to the last moment we could vouch for it. You are never billed twice.

## 7. Delete

```bash
sema-app app delete --name my-model
```

New sessions are refused at once, and replicas are removed once their sessions end.

## What is not here yet

- Automatic scaling on demand. `min_warm` is a fixed count today.
- HTTP streaming.
- A web dashboard, billing integration and SSO.
