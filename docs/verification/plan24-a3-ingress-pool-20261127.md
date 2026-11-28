# Plan 24 A3: pooled gateway-to-worker connections and fast path probes (local) — 2026-11-27

Local only: no cloud, no paid run, nothing deployed. Part of
[plan 24](../plan/24-session-path-and-recycle.md) workstream A. The bench numbers come from the
next paid run (`semaphore_gateway_upstream_connections_total{connection=reused}` and the A1
setup stages).

## Problem

Every session built a fresh `http.Transport` for the worker ingress and closed it afterwards. So
every session paid a new TCP connection plus a mutual TLS handshake to the worker: about two
Stockholm↔Finland round trips plus signing. Separately, a recycled replica became admittable only
after the gateway's path probe, which ran on the 2.5 s lease tick.

## Change

**`pkg/ingress/pool.go`: `TransportPool`, used through `GatewayClient.Transport(identity)`.**
- There is one long-lived transport per worker **epoch identity**
  (`semaphore://allocation/<id>/epoch/<n>`). A rotated or replaced worker gets a new identity and
  therefore a new transport, so a connection verified for one incarnation is never chosen for
  another.
- Replica and generation binding is still sent on every request, and the ingress checks it on
  every request. Tests assert one serving check per request on a reused connection.
- Bounds: 4 idle connections per worker, a 90 s idle timeout, an identity dropped after 180 s
  unused, at most 1024 identities (least recently used evicted first). `Close` empties the pool.

**`Warm` refills the pool in the background**, one warm per identity and class at a time. It never
fails a session.
- The worker ingress answers `OPTIONS` with `X-Semaphore-Ingress-Warm` with 204 itself
  (`pkg/ingress/worker.go`). That happens before the binding check, with no control-plane call,
  and the request never reaches the app. An older worker answers 400 for the missing binding,
  which still leaves a warm connection.
- **Go pools WebSocket-upgrade connections apart from plain requests.** The transport's connect
  key includes "HTTP/1 only", which is set only for `Connection: Upgrade` + `Upgrade: websocket`.
  So a plain request's idle connection can never serve a WebSocket session (found by test). WebSocket
  sessions therefore warm with the upgrade headers, and HTTP streams warm the plain class.
- The gateway calls `Warm` after every successful upstream dial. A WebSocket upgrade keeps its
  connection for good, and a stream holds its connection until the stream ends.

**No TLS session cache, deliberately.** The plan named a TLS session cache as the fallback, but
the test found a problem with it. After the same worker process rotated from epoch 1 to epoch 2,
a resumed TLS 1.3 session reused the epoch-1 peer-certificate check, so a fresh dial for the old
identity succeeded. Without the cache, that dial is refused (`TestPoolNeverCrossesWorkerIncarnations`).
Pooled connections already avoid most handshakes.

**Residual, documented:** an idle connection opened for an old identity stays usable for that
identity until its idle timeout. It is only chosen for a lease that names the old identity. The
directory's epoch fence (`BeginUpstream`) and the ingress's per-request serving check of the
current state still apply. Before this change, the same window existed for a session that dialed
just before rotation.

**Callers:**
- The gateway's WebSocket path (`app_proxy.go`) and HTTP stream path (`app_stream.go`) use the
  pool when the ingress client offers it (`AppIngressPool`). Otherwise they keep today's
  per-session transport.
- The directory gateway's path probes and resident lifecycle calls (`pkg/directory/appdir`) share
  the pool. A passing health probe of a freshly recycled replica therefore leaves a warm plain
  connection.

**Fast path probes (`pkg/directory/appdir/gateway.go`).** The probe now runs on its own loop,
`GatewayConfig.ProbeTick`. The default is 250 ms, and it is never slower than the lease tick. A
recycled replica becomes admittable within about 250 ms instead of up to 2.5 s. The cost is one
indexed `pendingIngressProbes` query per gateway per tick. Probes still never delay lease renewal,
and they run only while the gateway holds an unfenced lease.

## Tests

- `pkg/ingress/pool_test.go` (real authority, worker ingress and gateway certificates):
  - A second request reuses the connection, and the ingress still checks both requests.
  - Two epoch identities never share a transport, and the old identity is refused after rotation.
  - A warm-up leaves an idle connection without reaching the serving check or the app.
  - A WebSocket upgrade takes an upgrade-class warmed connection.
  - Eviction of idle and least-recently-used identities works, and a closed pool still serves
    without pooling.
- `pkg/gateway/ingress_pool_test.go`: four consecutive WebSocket sessions go through `AppProxy`, a
  real worker ingress and a real `GatewayClient`. Session 1 counts `connection=new` = 1, sessions
  2–4 count `connection=reused` = 3, and the ingress ran 4 serving checks. The test passed with
  `-race -count=3`.

## Gates (exit codes)

- `go build ./pkg/... ./cmd/...`, `go vet` on the changed packages: 0.
- `go test -race -count=1 ./pkg/gateway ./pkg/ingress ./cmd/sema-app`: 0.
- `go test -race ./pkg/directory/appdir ./pkg/appapi ./pkg/gateway ./pkg/ingress` against loopback
  PostgreSQL 17.11 and MinIO (`local_job.sh`, job `plan24-a3-pg`, cleanup confirmed and settled):
  appdir, gateway and ingress passed. appapi had 1 failure:
  `TestPgHostedArtifactUploadOnMinIO`, with `column "create_issued_at" does not exist`.
  **Pre-existing and unrelated.** `pkg/appapi/hosted_artifact_fixture_test.go` (last changed
  2026-11-22) never applies `infra/migrations/0073_create_operation.sql`, which the allocator
  has required since f32593b (2026-11-23). No SQL was changed here.
- The compiled-worker and Docker end-to-end tests (`SEMA_TEST_APP_BINARY`, `SEMA_TEST_DOCKER`)
  were not run. golangci-lint was not run.
