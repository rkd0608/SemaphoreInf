# Local opaque WebSocket transport verification (CORE-03a)

On 2026-11-13, the hardened session endpoint passed on macOS with three independent real clients
and the PostgreSQL-backed suites. The checkout was `3e1af21` with the working-tree CORE-03a
changes. No cloud resource was used.

## What changed

The session endpoint is still `GET /v1/apps/{app}/sessions`. Every check below runs before a
credential is redeemed or a slot is reserved
([handshake](../../pkg/gateway/app_handshake.go), [proxy](../../pkg/gateway/app_proxy.go)).

- **Two credential carriers.** Server clients send `Authorization: Bearer` with an API key or a
  session grant. Browsers send one `sema-grant.<grant>` subprotocol element. A request with
  both, two Authorization headers or two grant elements is refused with 400. A request with
  neither, or with another scheme, is refused with 401.
- **Reserved namespace.** Every subprotocol starting with `sema-` is reserved, in any letter case.
  Only the exact `sema-grant.` spelling carrying a session grant is accepted. API keys are never
  accepted in a subprotocol.
- **Origin.** A browser carrier requires an Origin header. Any Origin sent must be the gateway's
  own or listed in `--allowed-origins`. The list accepts only lowercase `scheme://host[:port]`,
  and a malformed entry stops the gateway before it registers.
- **Upgrade, route and query.** The route, GET, HTTP/1.1, `Connection: Upgrade`,
  `Upgrade: websocket`, a single version 13 and a 16-byte key are required. The
  `session_grant`, `sema_grant` and `access_token` query names are refused, as is any query or
  app subprotocol containing the credential, including percent-encoded forms.
- **Stripping.** The app receives only its own subprotocol offer and the query. It never
  receives the Authorization header, cookies, Origin or the reserved element.
- **Browser answer.** Chromium fails a handshake that offered subprotocols when the answer
  selects none. When the app selects none and the browser carrier was used, the gateway selects
  the `sema-grant.` element. The grant is already redeemed and single-use, and the page already
  holds it. This was found with the real browser. The Go client accepts either answer.
- **Close behavior.** A peer's close code and reason, including a close with no status, are
  forwarded to the other side after every earlier message. A side lost without a close frame is
  reported as 1001 `client_disconnected` to the app or 1014 `upstream_disconnected` to the
  client. Platform endings send 1008 for `idle_timeout` and `max_duration`, 1001 for
  `gateway_shutdown` and 1011 for authority endings. The app receives 1001 with the reason.
- **Bounds.** One 15-second deadline, configurable from 1 to 60 seconds, covers admission, the
  upstream dial and the connected receipt. The read limit is 16 MiB per message. Each direction
  uses one 32 KiB copy buffer, and a slow reader applies backpressure instead of queueing. Idle
  and maximum duration timers are unchanged. Waiting for a close answer is bounded at one second
  by default. After that the copiers' read context is cancelled, which drops the sockets.

## Real clients

The [fixture](../../tools/wsproof/README.md) ran the production `gateway.AppProxy` on loopback
in front of an opaque echo app. It used a single-use grant authority and served the app page on
a separate origin, `http://localhost:<port>`, which was the only allowed origin.

| Client | Case | Observed result |
| --- | --- | --- |
| Chromium 156 (Claude in-app browser) | Browser carrier from the allowed origin | Opened with `chat.v2`. UTF-8 text and a 70,000-byte binary message echoed exactly. |
| | App closes with 4003 `app-bye` | Client received 4003 `app-bye` with `wasClean: true`. |
| | Client closes with 4001 `client-bye` | App received 4001 `client-bye`. |
| | Replayed grant | Refused with 401 before opening. |
| | Only the grant element offered | Opened, `ws.protocol` was the reserved element and echo worked. The app saw no subprotocol offer. Before the fix, Chromium failed this handshake. |
| | App connection dropped | Client received 1014 `upstream_disconnected`. |
| | Idle limit of 1 s | Client received 1008 `idle_timeout`. The app received 1001 `idle_timeout`. |
| | `Sema-Grant.` case variant | Refused with 400 before admission. |
| | Page on `http://127.0.0.1:<port>` (not allowed) | Refused with 403 before opening. |
| Python `websockets` 16.1.1 | Bearer API key | Opened with `chat.v2`. Text and a 1,024,000-byte binary message echoed exactly. The client's 4005 `py-bye` reached the app. |
| | App closes with 4010 `server-done` | Client received 4010 `server-done`. |
| | Bearer session grant | Echo worked. |
| | Refusals | No credential 401. Bearer plus grant element 400. Key in query 400. `access_token` query 400. Foreign Origin 403. `sema-debug` subprotocol 400. App outside the key's scope 401. |
| Node 25.4.0 built-in WebSocket | Browser carrier with the allowed Origin | Opened with `chat.v2`. Binary echo worked and the 4007 `node-bye` close reached the app. |
| | Browser carrier without Origin | Refused with 403. |

Across the final run, nine sessions connected and all nine released. The release reasons were
`closed`, `client_disconnected`, `upstream_disconnected` and `idle_timeout`, as expected. All
nine upgrade requests the app received lacked an Authorization header, cookie, Origin, `sema-`
subprotocol and grant. The fixture was registered as a local job, stopped with SIGINT, and left
no process or listener. The job was then settled.

## Tests

- [Handshake and close tests](../../pkg/gateway/app_handshake_test.go) cover 23 refusal cases,
  none of which reached admission. They also cover the origin allowlist and the reserved-element
  answer, credential stripping, close forwarding both ways (1000, 4001, no status, 4002, 1014
  and 1001), the 1008 idle close, the 1009 read limit and the handshake deadline.
- The gateway tests passed eight consecutive runs with the race detector.
- The PostgreSQL grant tests passed unchanged. These include two gateway processes, foreign
  origin, mixed carriers, query credentials and malformed upgrades.
- `go test -race -count=1 ./pkg/... ./cmd/... ./tools/...` passed with PostgreSQL 17.11, MinIO
  and Docker through the local job wrapper. Cleanup was confirmed and the job was settled.
- `go build ./...`, `go vet ./...` and `go test -race ./...` passed. golangci-lint and ruff
  report no findings in the changed files.

## Not covered

- TLS termination in front of the gateway and a hosted browser origin. The hosted run is
  backlogged.
- WebSocket compression. The relay negotiates no extension on either hop.
- Ping and pong are answered per hop and are not relayed. Only text and binary messages count
  as activity for the idle timer.
- CORE-03b through CORE-03e (WebRTC signaling, admission, TURN and acceptance) remain open.
