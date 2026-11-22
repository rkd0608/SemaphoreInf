# Local HTTP-streaming pass-through (CORE-03f, Plan 22 B7), 2026-11-22

Local build only. No cloud, GPU, vLLM or browser run; no new authorization. The base-tier
contract promise — `appspec` accepts `"protocol": "http_stream"` — is now implemented end to
end at the platform's local scope instead of failing at placement.

## What was built

- **The streaming request route** (`pkg/gateway/app_stream.go`): `POST/GET/PUT/PATCH/DELETE
  /v1/apps/{app}/stream[/app-path]` admits one request with the same grants, slots,
  generations, leases, waits and release-once machinery as a WebSocket session
  (`AcquireGrant`/`Acquire`, watcher, `BeginUpstream`, one deferred `Release`). The method,
  path suffix, query and body are proxied to the pinned replica opaquely; the response's
  status, headers and bytes stream back with a flush per chunk and one 32 KiB bound. A slow
  reader applies backpressure through the channel rendezvous; the reader goroutine never
  touches the response writer, so nothing outlives the handler (the first draft violated
  that and the race detector caught the http server recycling its buffers).
- **Credentials never reach the app**: `Authorization`, `Cookie`, hop-by-hop framing, the
  platform's own headers and the whole `X-Semaphore-*` namespace are stripped before the
  upstream request; everything else is the customer's, unparsed. The response's
  `X-Semaphore-*` is overwritten (`X-Semaphore-Session-ID`, `Cache-Control: no-store`)
  before the body flows.
- **Usage from first byte to stream end** (CORE-03f): `Connected` is called when the first
  response byte reaches the client, so the durable usage row starts at the first byte; an
  empty but completed answer settles as a real answer with zero stream time. First-byte
  timing is recorded through the existing timing authority without parsing anything.
- **Bounds**: request size by the proxy's message bound (refused before admission when
  declared), upstream startup by the handshake deadline (upload included), idle and total
  duration by the spec's session limits. Endings: `closed`, `client_disconnected`,
  `upstream_disconnected`, `handshake_failed` (reached, answered nothing — restarts under
  reuse), `request_too_large`, `idle_timeout`, `max_duration`, an ended session's own
  reason, or `gateway_shutdown`. A parent ending always wins the label over the upstream's
  echo of it.
- **Durable gates opened**: the organization spec parser, the durable gateway's serving
  check and prepared-placement transport checks accept `http_stream` (unknown transports
  are still refused); the gateway-path replica probe already serves any HTTP method, and the
  worker ingress now flushes each write immediately (`FlushInterval: -1`) so streaming
  responses cross the epoch-authenticated hop incrementally without inspecting content
  types. No reroute for streaming: a request body that left the client cannot be replayed;
  a dial that never reached the app still marks the replica suspect (ADR-093).
- **Client** (`pkg/sessionclient/stream.go`): `StreamHTTP` redeems a one-use grant with the
  same admission-deadline and refusal contract as `DialWebSocket`; `ReadStream` observes
  first-byte time and chunk counts without interpreting bytes.

## Local acceptance (Go, `-race`)

`pkg/gateway/app_stream_test.go` covers the matrix: opaque method/path/query/headers/body
with the platform credential proven absent upstream; incremental chunks measured arriving
while the app is still producing (no full-response buffering); grant and API-key
admission; disconnect after the first byte settling exactly once; empty and error answers
as the app's own; no credential, wrong credential, unknown route and unsupported verbs
refused before admission; a declared oversized request refused without a slot; idle and
maximum-duration endings; CORS preflight. `pkg/directory/appdir` gains the durable-side
proofs (an http_stream revision parses, admits and releases through the gateway; prepared
placement serves it and still refuses unknown transports), and `pkg/sessionclient` covers
the client contract. Full `-race` runs: `pkg/gateway` 9.0 s, `pkg/directory/appdir` 69.2 s,
`pkg/sessionclient` 5.8 s, `pkg/ingress` 1.4 s (job `b7-appdir-ingress-race-7`, loopback
PostgreSQL 17, cleanup confirmed); golangci-lint `--new-from-rev=HEAD` reports 0 issues.

## Limits

- The load generator (`sema load`) still speaks WebSocket and WebRTC only, and the
  localstack suite has no http_stream fixture workload yet; those are the next bounded
  pieces before any R7 staging row uses this transport.
- The in-process dev authority (`appcontrol.Control`) remains WebSocket-only by design; a
  stack wired to it answers `http_stream` with its clear "not implemented by this gateway"
  refusal.
- Hosted acceptance (a digest-pinned vLLM image serving a small open LLM on an L40S with
  real incremental output, first-byte observations, usage settlement and cleanup) is R7
  work and needs the separately approved image bake and run; nothing here claims it, and
  the exact third-model pins remain open.
