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

## The load generator speaks the transport (added same day)

`sema load` now runs `"transport": "http_stream"` workloads (CORE-03f's load client): each
session is one admitted streaming request — the probe's single `request` body is sent, the
answer's chunks are matched against `first_media`, and gaps are bounded by `max_gap_ms`,
with first-chunk and gap observations recorded without interpreting bytes. The WebSocket
attempt's admission contract (fresh grant per attempt, edge-retry before any session
existed, capacity retry after its Retry-After) was extracted into one `attemptAdmission`
shared by both transports; the existing WebSocket retry tests pass unchanged. A streaming
request lives on a service context cancelled when the attempt ends, with the handshake
(response headers, upload included) bounded separately: the first draft tied the request to
the dial deadline and canceling it after admission killed the stream mid-read — caught by
the load tests and fixed with `http.Transport.ResponseHeaderTimeout` on a per-dial bound.
Workload validation accepts exactly one request with no setup, media, cadence, echo timing
or reconnect profile, and refuses a `request` on WebSocket workloads.

Evidence: seven new streaming tests in `pkg/loadtest` (validation; matched chunks with
settle-once; unmatched → `no_media`; endless stream held to its planned seconds; silence
before any byte; the app dying mid-stream → `disconnected`; edge refusals retried with a
fresh grant and capacity refusals after their Retry-After), and the whole `pkg/loadtest` and
`cmd/sema-app` packages under `-race` (19.6 s, 12.1 s), with golangci-lint
`--new-from-rev=HEAD` at 0 issues.

## The localstack harness row

The default local suite now includes `http-stream` (CORE-03f's end-to-end row): a
weights-free streaming fixture app in the same pinned Python image — it answers the
gateway-path health probe, and on its own `/v1/generate` path it streams twelve answer chunks
with a flush each, chunked, without any platform-facing semantics — added to the pinned local
asset pack as `http_stream-spec.json` and `http_stream.tar`. `Run.load` builds the streaming
workload (one request per session, `first_media` matching the answer chunks, bounded gaps)
against `/v1/apps/{app}/stream`, and the row deploys, loads and settles with the suite's
shared invariants: usage reconciles with the sessions clients saw, every session ended, and
no session, slot or provider resource is left open, held or doubly owned.

## Limits

- The `http-stream` row's end-to-end proof needs one interactive local run
  (`tools/with-test-identity.sh python3 infra/localstack/stack.py run --workload
  http-stream`): the local stack's tenant sign-in is a person's Auth0 browser login, so the
  rehearsal cannot run unattended. The row is registered in the default suite, so the next
  local suite run exercises it too.
- The in-process dev authority (`appcontrol.Control`) remains WebSocket-only by design; a
  stack wired to it answers `http_stream` with its clear "not implemented by this gateway"
  refusal.
- Hosted acceptance (a digest-pinned vLLM image serving a small open LLM on an L40S with
  real incremental output, first-byte observations, usage settlement and cleanup) is R7
  work and needs the separately approved image bake and run; nothing here claims it, and
  the exact third-model pins remain open.
