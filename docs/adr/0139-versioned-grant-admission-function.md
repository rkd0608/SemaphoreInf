# ADR-139 — Versioned transaction function for ordinary grant admission

Status: proposed contract with a local opt-in implementation, December 14, 2026. The user
requested the post-M0 work and then continuation. The Go default and Plan 25 promotion gates
remain. This source candidate is uncommitted; local proof does not approve a hosted default.

## Trigger and selected path

M0 failed P8 at capacity16 (26.7 ms p50 /153.5 ms p99). The current Go path uses six directory
round trips for warm grant admission. Plan25 D1 already proposes moving the transaction into
a versioned PostgreSQL function. This implements one selected path first: an ordinary
organization grant over WebSocket/HTTP stream. WebRTC attachment and resident admissions
keep the Go transaction; cold ordinary admissions still resolve the grant and serving spec
before entering the function. No model/engine/payload code is introduced.

## Contract

- Migration0097 adds `sema_admit_v1` and the grant's `admission_request` and
  `admission_max_duration_s`. Replay leaves an existing v1 unchanged. Behavioral changes after
  publication use a new function version, with side-by-side rollout and Go fallback.
- Warm ordinary admissions may use the serving cache as a candidate tenant/spec. The cache
  never authorizes a grant: the function verifies its hash, app, organization, audience,
  expiry and issuer before any hold, and repeats the check under grant/issuer locks. Bad,
  spent or revoked grants refuse. Database time establishes presentation and carries across
  later capacity waits. A cold cache retains the existing resolve path.
- Lock order follows the Go path: gateway member, organization, registry, grant+issuer,
  organization/app quotas, replica+agent. Quota locks and live counts are separate VOLATILE
  statements so counts see commits made while waiting for those locks under READ COMMITTED.
- Ready/revision/probed-ingress/suspect/generation/agent-lease filters, scarce-only FIFO,
  queue limits and bounded waiting for a locked free replica retain the Go policy. Capacity
  waits remain in Go; the function does not sleep to await capacity.
- A batch installs transaction-local lock/statement timeouts **before** executing the function.
  Setting `statement_timeout` inside an active SELECT is not the mechanism used to bound that
  SELECT. The two protocol statements execute in one implicit transaction/round trip. No
  client-side decision is required to decide whether speculative writes can commit.
- Slot/session/grant/revision/waiter writes are one atomic operation. A failed post-write fence
  or consume check raises inside a rollback scope before returning its typed refusal. Query
  errors and timeouts abort the implicit transaction.
- A repeat of the same internal request returns only that request's still-admitted session
  on the same live gateway and replica generation. Another request or gateway cannot recover
  it. The persisted duration cap does not grow on retry. A lost committed reply is verified
  through the existing exact-session recovery read and reloaded function receipt.
- SQL prefix/pick/write timing and aggregate/max directory-attempt timing are optional
  benchmark metadata. Capacity sleeps are outside attempt timings. P8 retains whole admission
  timing; P5's conservative attempt bound does not replace the independent lock-stall test.

## Selection and gates

`durable-gateway --admission function` selects this bounded path; the default is `go`.
A hosted config may explicitly freeze `admission_mode: "function"`; the hashed inputs, validation
and role bootstrap carry it to the gateway. No existing packet or live stack was changed.

The local tests cover ordinary/mixed-mode grants, single-use/idempotent recovery, quota
contention, FIFO and queue limits, issuer revocation, gateway fencing, post-write rollback,
lock and statement stalls, a lost implicit-commit reply and useful echo output. They are not
all of Plan25 C1–C4/F1–F5/L1, a Linux blackhole, full transport equivalence, or hosted L2.
All those relevant promotion gates, exact release review and paid approval remain before any
change of default. [Measured implementation and remaining gates](../verification/post-m0-admission-20261214.md).
