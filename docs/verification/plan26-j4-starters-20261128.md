# Plan 26 J4: starters and the local run loop, local, 2026-11-28

Local build only. No cloud, GPU or new authorization. It implements
[Plan 26](../plan/26-developer-journey.md) J4 and adds the `sema-app run` step of the
five-command journey.

## What was built

- **`sema-app init NAME [--template echo|llm] [--gpu TYPE]`** (`websocket` still works for echo).
  It refuses invalid names and unknown templates, and ends with the next commands.
  - **echo** (WebSocket, CPU): `app.json` now runs `python -u /app/server.py` from the image the
    `Dockerfile` builds, so editing `server.py` changes what runs locally and what deploys. Before
    this, `app.json` embedded the server as an inline `python -c` command that overrode the image.
    `--gpu L40S` sets `"gpu": {"type": "L40S", "count": 1}` and changes nothing else.
  - **llm** (vLLM over HTTP streaming, GPU, default L40S): the pinned public vLLM image and command
    from the Plan 23 benchmarks, serving `./weights` mounted at `/semaphore/artifacts/model` under
    the app's name. The project includes:
    - `fetch-weights.sh`: the pinned Qwen2.5-0.5B-Instruct revision, via `huggingface_hub`;
    - `request.sh`: mints a session grant and streams one completion with curl through
      `/v1/apps/<app>/stream/v1/completions`;
    - a README;
    - an empty weights manifest for `deploy` to fill.
- **`sema-app run`**, inside a project, does the following:
  - builds the `Dockerfile` for `linux/amd64` (the platform deploy builds) as
    `sema-local/<app>:dev`, and runs that image behind the local gateway;
  - creates the control and session tokens when they are not set;
  - shares the session token with `./client.sh` through `.sema/dev-session` (mode 0600, removed
    on exit).

  `app run --local-image` and a new agent option, `LocalImage`, run the locally built image in
  place of the spec's pinned one. The option is refused with exact image verification, the
  direct-command mode, a contained gateway, or an argument-like or whitespace value. Apps on
  other transports are told to use `deploy`.
- **`deploy` pins the weights manifest.** When `app.json` declares artifacts, `deploy` lists every
  regular file under `./weights` with its size and SHA-256, in path order, and writes that into
  `app.json`, the same way it pins the image digest. Changed weights are re-pinned on the next
  deploy. Hidden entries, such as Hugging Face's `.cache`, are skipped. Links and special files
  are refused by name.

## Evidence

| Check | Result |
| --- | --- |
| `TestInitWebSocketStarter` (updated): echo runs `/app/server.py`; the Dockerfile copies `server.py` there; proof, fixture, `.dockerignore`, executable client; existing project not overwritten | pass |
| `TestInitStarterTemplatesAndGPU`: `--gpu L40S` spec; llm spec (http_stream, L40S, mount path, served name, empty manifest) valid once pinned; scripts executable; next steps printed; bad template, bad name and missing name refused | pass |
| `TestDeployPinsTheWeightsManifestFromTheDirectory`: 2 files pinned in order with exact size and digest, `.cache` skipped, the deployed spec carries them, a changed file re-pinned; `TestDeployRefusesASymlinkInWeights` | pass |
| `TestAppReplicaRunsTheLocalDevelopmentImage` (fake Docker): `docker create` uses `sema-local/echo:dev`, not the pinned image; four unsafe combinations refused | pass |
| **Real round trip on this Mac** (Docker Desktop, built binary) | pass (details below) |
| `go test -race ./cmd/sema-app ./apps/...` | pass |
| `go test -race ./pkg/agent` | 13 failures, all the **pre-existing** echo source/spec drift (`echoSpec`: `apps/echo/server.py` gained `serve()` and TLS; the inline copy in `apps/examples/echo.json` was not updated). The new test passes. |

The real round trip ran these steps:
1. `sema-app init demo-echo`, then `sema-app run` with no tokens set. It built the image, the
   gateway became ready, and the dev token file had mode 0600.
2. `./client.sh` passed 2 of 2 exchanges, and the running container's image was
   `sema-local/demo-echo:dev`.
3. Ctrl-C left 0 containers and removed the token file.
4. Editing `server.py` to reverse replies and running again made the client fail with
   "response type or bytes differed". That shows the edited code is what runs.
5. After switching the build to `linux/amd64`, there was no base-platform warning, the client
   passed, and 0 containers were left.

## Limits and open items

- **The llm starter was not run.** It needs a GPU worker, the 1 GB weights and a staging window
  (J8). Its spec mirrors the benchmark spec that served on an L40S in Plan 23 Phase 2, with
  `recycle: reuse` and the app name as the served model name.
- `sema-app run` serves WebSocket apps only. HTTP-streaming and WebRTC apps must be tried with
  `deploy` for now.
- The echo starter's `app.json` keeps the pinned base image as a placeholder until the first
  deploy pins the built digest. `--no-build` with that placeholder would run the base image
  without `server.py`.
- The echo drift in `pkg/agent` is unchanged. Plan 26's open items ask the user which side is
  current before fixing it.
- `request.sh` needs `SEMA_GATEWAY_URL` and `python3`. `sema-app connect` (J5) replaces it.
