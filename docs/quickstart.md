# Quickstart: from nothing to a live realtime app

Semafore runs your realtime model — voice, video, a world model, anything that serves sessions —
from a container and one JSON file. Each client session gets its own slot on a worker, your
server can be restarted cleanly between sessions, and you are metered in session-minutes.

You never tell us what engine or architecture is inside. If your container serves WebSocket
sessions, WebRTC, or streaming HTTP on a port, it can run here.

This guide uses the CPU echo app. Hosted access and capacity must be arranged for your pilot.

## 1. Install

```bash
curl -fsSL https://get.semafore.app/install | bash
```

The script downloads the `sema-app` build for your Mac or Linux machine, checks it against the
published checksums, installs it to `~/.local/bin`, and adds that to your `PATH`. Open a new
terminal afterwards. Upgrade later with `sema-app upgrade`. Windows users: run it in WSL2.

Check your setup at any time:

```bash
sema-app doctor
```

This is an assisted pilot. Obtain pilot access for your sign-in identity before
continuing; successful installation alone does not grant hosted access. App names
are currently globally reserved (ADR-121); choose a unique name. Organization-qualified
name migration remains separate.

### Pilot behavior and limits

| Operation | Supported behavior |
|---|---|
| Graceful worker retirement | Stops new admission and waits for existing sessions to end. |
| Worker crash or network loss | Can interrupt sessions. Clients must handle disconnects and reconnect; transparent recovery is not promised. |
| Startup from zero | Depends on the image, weights and available capacity. Arrange warm capacity when your timeout requires it. |
| Availability and pricing | No contractual pilot availability or startup SLO is offered here. Confirm the capacity policy and pricing with the pilot operator; marketing rates are examples. |
| Models and prepaid billing | Available only when enabled by the deployment operator. Real engine and payment qualification is separate from ordinary app deployment. |

## 2. Sign in

```bash
sema-app auth login
```

Your browser opens Semafore's console. Confirm the code shown in your terminal. The CLI
remembers your organization, so later commands need no `--org`.

If this is your first sign-in, you have no organization yet. Create one; the CLI remembers it:

```bash
sema-app org create --name NAME
```

If you belong to several organizations, pick one:

```bash
sema-app org use ORG_ID
```

In CI, set `SEMA_API_KEY` to a scoped service key instead of signing in.

## 3. Create a project

```bash
sema-app init my-app
```

```bash
cd my-app
```

This writes a small WebSocket echo app: `server.py`, a `Dockerfile`, `app.json` (what Semafore
needs to know about it), and a test client. `app.json` is your project file: inside this
directory, commands know which app you mean.

To start from a streaming LLM on a GPU instead, use `sema-app init --template llm my-llm`. To
put any app on a GPU, add `--gpu L40S`.

## 4. Run it on your machine

This step needs Docker.

```bash
sema-app run
```

`run` builds your `Dockerfile` and serves the app behind a local gateway. When it says `ready`,
open another terminal, `cd` into `my-app`, and try it (`run` prints the exact line):

```bash
./client.sh
```

Edit `server.py` and run again: what you run is what you built. Press Ctrl-C to stop.

## 5. Deploy

```bash
sema-app deploy
```

`deploy` does four things:

1. It builds your image and pushes it to Semafore. You don't need your own registry.
2. It pins the exact image digest (and, for apps with weights, every weight file's checksum)
   in `app.json`.
3. It uploads weights from `./weights`, if your app has any. Files already uploaded are not sent
   again.
4. It deploys and waits until the app is live, printing each step.

If you press Ctrl-C, the deploy keeps going. To use your own registry instead, pass
`--registry HOST/NAMESPACE`.

### Import public weights during deploy

For public files whose sizes and SHA-256 hashes are already pinned in `app.json`, add
`artifact-source.json` beside it. Explicit files use this shape (replace the example URL
and path with your real pinned release and manifest path):

```json
{
  "source_revision": "release-123",
  "sources": {
    "weights/model.bin": "https://models.example/releases/123/model.bin"
  }
}
```

Then run `sema-app deploy` again from the project directory.

Semafore imports and verifies the files near storage instead of uploading them from your
computer. It waits for the import to succeed before deploying. No local `weights` directory
is needed for this path. Remove the source file to return to local/private uploads; an
explicit `--weights` argument cannot be combined with it.

For a public Hugging Face model repository, a source description can instead contain
`huggingface.repository` (`owner/repository`) and `huggingface.revision` (the full 40-character
lowercase commit hash). The CLI constructs file URLs at that commit for every manifest path.
Branch names, tags and shortened hashes are refused. File sizes and SHA-256 hashes still need
to be pinned in `app.json`; the CLI does not discover a model's manifest or trust its filename
as a checksum. See [Hugging Face's revision documentation](https://huggingface.co/docs/huggingface_hub/en/guides/download#from-specific-version).

The operator must enable public imports and allow the source and redirect/CDN hostnames.
Source descriptions cannot contain URL credentials or query tokens. Private remote-source
authentication is not supported; use the existing local upload path for private files.

The CLI prints the import job ID and saves it in the deployment timing report. Ctrl-C stops
waiting without cancelling that durable job. You can inspect or explicitly cancel it:

```bash
sema-app artifact import-status --job IMPORT_JOB_ID
sema-app artifact import-cancel --job IMPORT_JOB_ID
```

`sema-app artifact import` also imports the current project's source file without deploying.
Rerunning an identical active or successful request finds the same job. A failed or cancelled
request can start a new attempt; verified blobs can be reused. Switching to a new app incarnation
invalidates jobs from its earlier identity. Terminal job status is eligible to expire
after seven days; resubmitting the same successful request refreshes it. Your verified
artifact is separate from this job-status history.

## 6. Try the live app

```bash
sema-app connect --message "hello"
```

`connect` opens one real session, prints the app's reply, and shows how long it took. For a
streaming HTTP app, send a request body instead, for example `--body @request.json`.

## 7. Watch and operate it

```bash
sema-app app status
```

```bash
sema-app app logs --follow
```

```bash
sema-app app usage
```

`status` shows the live and desired versions, workers and free slots. `logs --follow` streams
your app's output. `usage` shows sessions and session-minutes.

## 8. Delete it

```bash
sema-app app delete
```

It asks you to type the app's name first. In a script, pass `--yes` instead; without it, a
delete that is not run in a terminal refuses rather than deleting.

New sessions are refused at once. Live sessions finish, workers stop, and then the app is
deleted. The command waits and tells you when it is done; Ctrl-C leaves the delete running.

---

## Reference

### `app.json`

| Field | Meaning |
|---|---|
| `name` | Lower-case name. It becomes your session URL. |
| `image` | Your container, pinned by `@sha256:` digest, so exactly what you tested runs. `deploy` sets this when it builds your `Dockerfile`. |
| `command` | What starts your server inside the container. |
| `port` | Where your server listens inside the container. |
| `path` | The WebSocket path, or the HTTP path for a streaming app. |
| `protocol` | `websocket`, `webrtc` or `http_stream`. |
| `health.path` | Returns HTTP 200 once your model is loaded. |
| `health.startup_timeout_s` | Allow for weight loading. Large models take minutes. |
| `gpu` | GPU type and count per replica. Use `"type": "", "count": 0` for CPU-only. |
| `sessions_per_replica` | How many concurrent sessions one replica can serve. We never exceed it. |
| `session.idle_timeout_s` | A session with no traffic either way ends after this. |
| `session.max_duration_s` | A session ends after this however active it is. |
| `recycle` | `restart_after_session` restarts your server after each session, so no state leaks between users; the GPU is checked back at idle before reuse. `reuse` keeps it running. |
| `scaling.min_warm` / `max_replicas` | Replicas kept loaded and waiting, and the most we start. |
| `artifacts` (optional) | Weights mounted read-only at `mount_path`. `deploy` fills `files` from `./weights`. |
| `probe` (optional) | One WebSocket message (`send`) and the reply it must start with (`expect`). A replica takes sessions only after this exchange succeeds. |
| `process` (optional) | Set `"process": {"pid1": true}` if your image must be PID 1 itself (for example s6-overlay). Otherwise we start your server under a tiny init process. |

**If your engine downloads its own weights,** point it at an exact, pinned local path in your
image or in `./weights`. Do not give it a model name to resolve at start: an engine can resolve
a different version than the one you tested.

### Connecting clients from your product

Your backend mints a one-use **session grant** with an app-scoped `sessions:mint` service key,
and your client uses it to open one session:

```bash
sema-app session grant --output json
```

- **WebSocket:** open `wss://<gateway>/v1/apps/<app>/sessions` with
  `Authorization: Bearer <grant>`. A browser, which cannot set headers on a WebSocket, passes it
  as a subprotocol element instead: `new WebSocket(url, ["sema-grant." + grant, "your-protocol.v1"])`.
  Your server sees only `your-protocol.v1`.
- **HTTP streaming:** send your request to `https://<gateway>/v1/apps/<app>/stream/<your path>`
  with the same header. Your server receives the request on its own path. We never parse the
  body or the response.
- The response header `X-Semaphore-Session-ID` names the session. Bytes flow both ways
  untouched: we never read or change your protocol.

The [reference clients](../apps/clients/README.md) show a WebSocket exchange and how to admit a
browser over WebRTC.

**If no replica is free,** the gateway waits briefly, then refuses with HTTP 503 and
`Retry-After`. It never puts two sessions into one slot. If the gateway itself is overloaded,
it refuses a new session at once with HTTP 503, `Retry-After` and `gateway overloaded`.

**Closing.** Close codes and reasons sent by either side reach the other side unchanged. When
the platform ends a session, the client receives:

| Code | Reason | Meaning |
| --- | --- | --- |
| 1000 | `ended_by_org` | The organization ended the session. |
| 1008 | `idle_timeout`, `max_duration` | A session limit was reached. |
| 1001 | `gateway_shutdown` | The gateway is restarting. Reconnect. |
| 1014 | `upstream_disconnected` | Your server's connection was lost without a close frame. |
| 1011 | other reasons | The session authority ended the session. |

### Usage and failures

A session is metered from the moment both sides are connected until it ends. If our
infrastructure fails mid-session, the session ends explicitly and you are billed only up to the
last moment we could vouch for it. You are never billed twice.

The CLI exits with 2 for usage errors, 3 for authorization, 4 for retryable capacity, 5 for wait
timeouts, 130 for interruption, and 1 for other failures. `--output json` gives machine-readable
results on the commands that support it.
