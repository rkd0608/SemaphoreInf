# Plan 26 J5: `sema-app connect`, local, 2026-11-28

Local build only. No cloud or new authorization. It implements the CLI half of
[Plan 26](../plan/26-developer-journey.md) J5. The browser test page in the console is not built.

## What was built (`cmd/sema-app/connect.go`)

`sema-app connect`, inside a project, tries the deployed app once and prints the app's reply on
stdout and the timings on stderr. For example:

`session 090b… · grant 5 ms · first output 20 ms · total 20 ms · 33 bytes in 1 chunks`

- **WebSocket.** It dials through `DialWebSocketRetrying` (the ADR-095 retry with a fresh grant),
  sends `--message`, prints the reply (binary replies as a byte count), and closes normally.
- **HTTP streaming.** It sends `--body JSON|@FILE` (POST; GET when empty) to app.json's path (or
  `--path`) through `StreamHTTP`, and writes the bytes as they arrive. An HTTP 4xx or 5xx from
  the app is printed and then reported as an error.
- **WebRTC** needs a browser. `connect` says so and points to the console.
- **Model-agnostic.** `connect` sends the bytes it is given and prints what comes back. It has no
  OpenAI, audio or frame knowledge.
- **Grants.** Only an app's `sessions:mint` key can mint grants, by design.
  - A session key in `SEMA_API_KEY` (CI) mints directly.
  - For a person (owner or admin), `connect` creates a 5-minute key limited to the app, mints with
    it, and **revokes it on exit**. Both steps are audited.
  - Others are told what they need.
- **Gateway address.** `SEMA_GATEWAY_URL` if set (`ws`/`wss` accepted), otherwise the API origin,
  which hosted staging routes session paths through (`infra/terraform/staging/edge.tf`).
- `--output json` prints a `connectResult` instead of the reply. Defaults come from the project
  and the remembered organization (J2).
- **Starters.** The llm starter's `request.sh` now runs `sema-app connect` with a completion
  body, with the app name filled in at `init`. The echo README shows
  `sema-app connect --message "hello"`.

## Evidence

| Check | Result |
| --- | --- |
| `TestConnectWebSocketSendsAndPrintsTheReply`, `TestConnectHTTPStreamPrintsBytesAsTheyArrive`, `TestConnectRefusals` (WebRTC, unknown path, plain http off loopback, a refused grant), `TestConnectGatewayDefaultsToTheAPIOrigin` (fake gateway) | pass |
| `TestPgConnectThroughARealGateway` (PostgreSQL 17.6, real API, real durable gateway `appdir.NewGateway` + `gateway.NewAppProxy`, live upstream WebSocket app): the run below | pass |
| `TestInitStarterTemplatesAndGPU`: the llm `request.sh` uses `connect` with the app's name as the model | pass (it first caught a shadowed variable that put the file name in the body) |
| `go test -race ./cmd/sema-app` | pass, 126.1 s |

The real-gateway test ran these steps:
1. `sema-app connect --message ping` with no other flags in a project, signed in as the owner,
   printed `echo: ping`. Timings were grant 5 ms and first output 25 ms.
2. `--output json` returned the result with a 32-hex session ID.
3. Two `sema-app-connect` keys were created and both were revoked.
4. Both sessions settled as `ended`.
5. The grant never reached the app.

## Limits and open items

- **No hosted run.** Timings over the public edge and to a GPU worker come with J8. The llm
  `request.sh` has not streamed from a real vLLM yet.
- **The console test page (the second half of J5) is not built.** WebRTC apps cannot be tried
  from the CLI.
- **A developer (not owner or admin) cannot use `connect`** without a `sessions:mint` key.
  Whether developers should get short-lived session keys is a permissions decision.
- `connect` sends one message or one request. Interactive or multi-turn sessions are for the
  app's own client.
