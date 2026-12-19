# ADR-151 — Realtime speech API: `/v1/realtime` as a payload-blind front door

Status — **accepted (user, 2026-12-17)** (Plan 39 R1). Nothing here is built. Decisions marked
*(user, 2026-12-17)* were made by the user in [Plan 39 §1](../plan/39-open-model-releases.md) or in
answer to this ADR's review questions (§14); the user accepted the rest as written. R2, R3 and R4 build
from this text.

Keeps [ADR-056](0056-black-box-realtime-app-contract.md) (the gateway never reads payloads) and
[ADR-090](0090-capacity-aware-admission.md) (capacity refusals are 503 with `Retry-After`). Extends the
session grant of migration 0017 and the versioned admission function of
[ADR-139](0139-versioned-grant-admission-function.md). Catalog, revisions, licence classes and prices
are in the companion [ADR-152](0152-model-catalog-revisions-licences.md).

**Video classes** (world models, avatars) use the same front door, credentials, control channel, limits
and billing clock under the addendum [ADR-155](0155-realtime-video-sessions.md); their encoding is
[ADR-154](0154-video-encoding-ownership.md).

Research: [`reports/Realtime speech API design.md`](../../reports/Realtime%20speech%20API%20design.md).

## 1. Context

Plan 39 lists new open speech-to-speech models as hosted endpoints. Developers already have OpenAI
Realtime clients (OpenAI SDKs, Agents SDK, LiveKit, Pipecat, LiteLLM). Serving exactly
`/v1/realtime?model=` lets them switch with a base URL and a key. Semafore already has the session
machinery underneath: `/v1/apps/{app}/sessions`, `/webrtc-sessions` and its signaling and resume
routes (`parseAppRoute`, `pkg/gateway/app_webrtc.go`), single-use session grants
(`app_session_grants`, migration 0017; `IssueSessionGrant`, `pkg/directory/appdir/session_grants.go`),
capacity-aware admission (`admitSession`, `pkg/gateway/app_proxy.go`), and exactly-once session
metering (`app_usage`, migration 0004).

The constraint that shapes everything: the gateway is payload-blind (ADR-056). It can see that a
frame went in a direction at a time; it cannot read `session.update`. So everything that speaks the
OpenAI event vocabulary runs **inside the app container**, in a shared **protocol adapter** library
(semafore-engines, R2), and the gateway tells the adapter what it needs to know through a small
**control channel** (§9).

This ADR is the contract between three pieces built in parallel:

| Piece | Owner | Reads |
|---|---|---|
| R2 protocol adapter and conformance suite | semafore-engines | §5–§9 |
| R3 gateway front door | SemaphoreInf `pkg/gateway`, `pkg/appapi`, `pkg/directory/appdir` | §2–§4, §6–§10 |
| R4 catalog and billing | SemaphoreInf, with ADR-152 | §3, §10, §11 |

## 2. Endpoints and credentials

The public host is `api.semafore.app` *(user, 2026-12-17)*. The routes are served by the gateway
that serves `/v1/apps/*` today; R3 adds a public load-balancer rule sending `/v1/realtime*` to the
gateway.

| Purpose | Method and path | Credential | Status |
|---|---|---|---|
| Server WebSocket | `GET wss://api.semafore.app/v1/realtime?model=<ref>` (upgrade) | `Authorization: Bearer <api key>` | R3 |
| Browser WebSocket | same URL | subprotocol `sema-grant.<grant>` or `openai-insecure-api-key.<grant>` | R3 |
| WebRTC call | `POST https://api.semafore.app/v1/realtime/calls?model=<ref>`, body `application/sdp` offer, `201` with `application/sdp` answer | `Authorization: Bearer <grant>` | R3 |
| Mint a browser credential | `POST https://api.semafore.app/v1/realtime/client_secrets` | `Authorization: Bearer <api key or realtime:mint key>` | R3 |
| Model list | `GET /v1/models` (exists, `pkg/appapi/model_apis.go`; extended by ADR-152) | none | R4 |
| Model detail | `GET /v1/models/{owner}/{name}` and `…/{name}@{YYYY-MM-DD}` | none | R4 |
| WebRTC sideband | `wss://…/v1/realtime?call_id=<id>` | API key | **phase 2**, not in this ADR |
| Native surface | `/v1/apps/{app}/…` (unchanged) | as today | exists |

**API key.** An organization service key with the `models:invoke` scope (`OrgInvokeModels`,
`pkg/directory/appdir/model_credit.go`), the same key that calls `POST /v1/audio/speech` today. It
both connects and mints client secrets, as an OpenAI key does.

**Mint-only key** *(user, 2026-12-17)*. A new org service-key scope, `realtime:mint`, may call
`client_secrets` (and its revoke route) and nothing else: it cannot open a session itself. It is not
bound to an app; it mints for any ref its org may use (catalog models and the org's own realtime
apps). It joins the key-scope check constraint (last changed by migration 0096) as a scope that must
stand alone, like `sessions:mint`. *Correction to Plan 39 §3.1, which
named `sessions:mint` for minting:* today a `sessions:mint` key is bound to exactly one app of its own
org (`app_org_session_issuers`, migration 0017; enforced in `issueOrgKey`,
`pkg/appapi/organizations.go`) and cannot name a catalog model. An existing app-bound `sessions:mint`
key may still mint for its one app through `client_secrets`. Legacy tenant keys (`app_api_keys`,
ADR-058, resolved by `TenantForKey`) keep working on `/v1/apps/{app}/sessions` and are **not**
accepted on `/v1/realtime`: they have no credit account.

**Grants in browsers only.** The value after `openai-insecure-api-key.` must be a session grant
(`sg_` + 64 hex, `appcontrol.SessionGrantPrefix`). An API key presented there is refused with `401`
`api_key_in_browser`, so the OpenAI-named subprotocol never carries a real key *(user, 2026-12-17:
accept the alias; it only ever carries our grant)*. The whole `openai-insecure-api-key.` prefix joins
the reserved `sema-` namespace in `pkg/gateway/app_handshake.go`: it is stripped before the offer
reaches the app. If the client also offers `realtime`, the adapter selects it.

**Not forwarded to the app:** the `model` query parameter, every `Sema-*` / `Semafore-*` request
header from the client, and every credential. The app learns the model from the grant claims (§9.1).

## 3. Model references

```
model-ref   = catalog-ref / app-ref
catalog-ref = owner "/" name [ "@" date ]
owner       = 1*39( a-z / 0-9 / "-" )     ; starts with a-z or 0-9
name        = 1*64( a-z / 0-9 / "-" / "." ) ; starts with a-z or 0-9
date        = 4DIGIT "-" 2DIGIT "-" 2DIGIT ; a revision id, ADR-152 §3
app-ref     = app name                      ; ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ (appspec.ValidName)
```

Lower case only; a ref that matches neither form gets `400 invalid_model`. Resolution:

1. **Contains `/` → catalog model** (ADR-152). `owner/name` follows the floating alias;
   `owner/name@YYYY-MM-DD` is a pinned revision. The result is one catalog revision and the
   Semafore-org app that serves it.
2. **No `/` → app name.** App names are global (`app_registry.app` is the primary key, migration
   0005). The ref resolves **only** when the caller's credential belongs to the org that owns the app
   (`app_registry.tenant_id` = the key's org, or the grant's org). Every other case — unknown name,
   another org's app, a deleted app — gets the same `404 model_not_found`, so app names don't leak
   *(user, 2026-12-17)*. An app of the caller's own org that does not declare the realtime adapter
   (§9.4) gets `409 model_not_realtime`.
3. Catalog owners (`qwen`, `nvidia`, …) and app names are disjoint by grammar: app names never contain
   `/`. No owner slug needs reserving against org names.
4. The Semafore org's own catalog apps are addressable by their app names only from the Semafore org.
5. Today's TTS model ids (`[a-z0-9][a-z0-9.-]{0,63}`, `idPattern`, `pkg/modelapi/catalog.go`) have no
   `/`; on `/v1/realtime` they resolve as app names and get `model_not_found`. They stay on
   `/v1/audio/speech`.

Resolution runs once, at admission (or at mint, for a grant). A grant stores the **resolved
revision**, so an alias that moves after minting does not change what the grant opens.

## 4. Browser credentials: `client_secrets`

### 4.1 Request

`POST /v1/realtime/client_secrets`, `Content-Type: application/json`, API key as bearer. OpenAI's
GA body, plus `x_semafore`. Unknown top-level fields are refused (`unsupported_parameter`).

```json
{
  "expires_after": { "anchor": "created_at", "seconds": 60 },
  "session": {
    "type": "realtime",
    "model": "qwen/qwen3-omni",
    "instructions": "You are a helpful support agent.",
    "audio": { "output": { "voice": "Chelsie" } }
  },
  "x_semafore": {
    "max_session_seconds": 600,
    "max_spend_micros": 500000,
    "end_user_id": "user-1234",
    "locked": ["instructions", "audio.output.voice"]
  }
}
```

| Field | Rule |
|---|---|
| `expires_after.seconds` | Time to **connect**, 10–600, default **60** (today's fixed 60 s window becomes the default). Above 600 → `400 invalid_value`. OpenAI's default of 600 s is not copied: a grant is a connect ticket, not a session lifetime. |
| `session.type` | `"realtime"` or absent. |
| `session.model` | Required. A model ref (§3), resolved now. |
| `session.*` other fields | Stored as the **preset**; the adapter applies it as the first effective `session.update`. Validated only for size here (§9.1); the adapter validates content. |
| `x_semafore.max_session_seconds` | 1 to the model's maximum (catalog 3600). Default: the model's maximum. |
| `x_semafore.max_spend_micros` | Integer micro-USD, ≥ the price of 60 s. A per-session spend cap: the gateway ends the session when its own charge reaches it (§11.4), whatever the org balance. Catalog refs only; with an app ref it is refused (`unsupported_parameter`), since app sessions are not charged per second (§11.9). Default: no cap beyond `max_session_seconds`. *Correction to Plan 39 §3.3's `max_spend_credits`: the ledger counts micro-USD (migration 0096), so the field does too.* |
| `x_semafore.end_user_id` | Optional, 1–128 printable ASCII. Recorded on the session and passed to the container. Not validated as a person. |
| `x_semafore.locked` | Session paths the client may not change. Allowed: `instructions`, `audio.output.voice`, `audio.input.turn_detection`, `output_modalities`, `tools`, `tool_choice`. A path in `locked` that the preset does not set locks it to the model's default. |

Always locked, whatever `locked` says: the model, `max_session_seconds`, `max_spend_micros`. If the
preset sets `tools`, `tools` and `tool_choice` are locked (a tool allowlist the browser can widen is
no allowlist).

### 4.2 Response

`201`, `Cache-Control: no-store`. OpenAI's shape, plus `x_semafore`:

```json
{
  "value": "sg_9f2c…(64 hex)",
  "expires_at": 1797532800,
  "session": { "type": "realtime", "model": "qwen/qwen3-omni", "instructions": "…", "audio": { "output": { "voice": "Chelsie" } } },
  "x_semafore": {
    "resolved_model": "qwen/qwen3-omni@2026-12-17",
    "max_session_seconds": 600,
    "max_spend_micros": 500000,
    "locked": ["model", "max_session_seconds", "max_spend_micros", "instructions", "audio.output.voice"],
    "end_user_id": "user-1234",
    "ice_servers": [
      { "urls": ["turn:turn.semafore.app:3478?transport=udp", "turns:turn.semafore.app:443?transport=tcp"],
        "username": "1797533400:sg-9f2c…", "credential": "…" }
    ]
  }
}
```

`expires_at` is Unix seconds, as OpenAI's. Nothing is charged or reserved at mint; the mint itself is
free.

`x_semafore.ice_servers` *(user, 2026-12-17)* holds short-lived credentials for the managed TURN relay
the WebRTC create route already uses (ADR-078), in the `RTCIceServer` shape a browser passes to
`RTCPeerConnection`. They expire with the grant's connect window plus `max_session_seconds`, and are
tied to this grant. The Semafore SDK and playground use them; stock OpenAI browser code ignores the
field and connects with direct ICE (§10). The host names above are illustrative; R3 uses the
deployment's configured TURN relay.

*Amendment (orchestrator, 2026-12-17):* the replica is not known at mint, so the credential minted
here is peer-less (scoped to the grant, not to a relay peer); admission binds it to the admitted
replica's relay address, and it carries no relay permission before that.

### 4.3 What the grant row must carry

Today's row (`app_session_grants`): `token_hash`, `issuer_id` (an app-bound issuer key), `org_id`,
`app`, `audience = 'app-websocket'`, `expires_at`, `max_duration_s` (1–86400), `session_id`
(single use), plus `admission_request` and `admission_max_duration_s` (migration 0097). R3/R4 add,
in a migration numbered at build time (0107 is taken by the R0 billing work in progress):

| New field | Why |
|---|---|
| `payer_org_id` | The caller's org. Differs from `org_id` (the owner) for catalog models (§11.5). |
| `issuer_key_id` | The minting key when it is a `models:invoke` or `realtime:mint` key, which has no `app_org_session_issuers` row. `issuer_id` stays for app-bound minting keys; exactly one of the two is set. |
| `purpose` | `api` or `playground` (§4.5). |
| `model_ref`, `catalog_revision` | The ref as given and the resolved revision (NULL for app refs). |
| `max_spend_micros` | Spend cap; NULL for app refs. |
| `end_user_id` | Optional. |
| `session_preset` (JSONB), `locked` (TEXT[]) | Passed to the container at attach (§9.1). |
| `revoked_at` | Revocation before use (§4.4). |

Grant admission is the versioned SQL function `sema_admit_v1` (migration 0097). Its header says a
deployed version is never replaced in place, so these semantics land as `sema_admit_v2` (ADR-139).

### 4.4 Rules

- **Single use** (as today: `session_id UNIQUE`). A second connect gets `401 invalid_grant`.
- **Connect window** `expires_after.seconds`, never past the minting key's own expiry (as today's
  `LEAST(k.expires_at, …)`).
- **Revocation.** The minting key may revoke an unused grant with
  `POST /v1/realtime/client_secrets/revoke`, body `{"value": "sg_…"}` → `204` (a POST, so the
  secret never appears in a URL or access log). Revoking a used grant does nothing; end a live session with the
  existing session-end route (ADR-075). Revoking the minting key revokes its unused grants (as today:
  admission checks `k.revoked_at IS NULL`).
- **A leaked grant can't mint**: grants are not keys and no route accepts a grant as a minting
  credential.

### 4.5 Playground grants

The console mints playground grants for a signed-in user through its own authenticated route
(R5), never through an API key. They carry `purpose = playground`, are charged to the user's org's
credit (which holds the free credits, ADR-152 §8), and are the only credential that can open a
non-commercial model (`model_not_licensed_for_api` otherwise, ADR-152 §5). Playground grants always
lock everything the console sets.

## 5. Protocol

The base is **OpenAI Realtime GA** event names (not the retired beta names), `session.type:
"realtime"` *(user, 2026-12-17: an OpenAI Realtime subset with published per-model conformance)*.

### 5.1 Event tiers

| Tier | Rule | Events |
|---|---|---|
| 1 — identical | Same name and meaning as OpenAI GA. Every **turn** model supports the core set; anything else is per model. | Client: `session.update`, `input_audio_buffer.append`/`commit`/`clear`, `conversation.item.create`, `response.create`. Server: `session.created`, `session.updated`, `input_audio_buffer.committed`/`cleared`/`speech_started`/`speech_stopped`, `conversation.item.added`/`done`, `response.created`/`done`, `response.output_audio.delta`/`done`, `response.output_audio_transcript.delta`/`done`, `response.output_text.delta`/`done`, `error`. Per model: `response.cancel`, `conversation.item.truncate`, `conversation.item.delete`, tool-call events, input transcription events. |
| 2 — OpenAI name, extra fields | Stock clients ignore the extras. | `session.created.session.capabilities` (§5.3); `response.done.response.usage.x_semafore.audio_seconds` (`{"input": n, "output": n}`, seconds as numbers); `turn_detection.type: "semafore_model"` (the model decides when to speak). Token fields in `usage` only when the engine reports them. |
| 3 — duplex vocabulary | vLLM-Omni's names, **unprefixed** *(user, 2026-12-17)*, same payloads as the pinned vLLM-Omni version. | `response.listen`, `overlap.decision`, `playback.ack`, `session.resume`. |
| 4 — platform events | Prefix `semafore.`; server → client only. | `semafore.session.going_away`, `semafore.credits.low`, `semafore.latency`, `semafore.warning` (§5.4). |

**Ordering rule (load-bearing for billing).** The adapter's **first** server frame on every session
is `session.created`. Nothing precedes it. The gateway uses the first upstream frame as the
billing start without reading it (§11.1).

### 5.2 Honesty rules

- An operation the model does not support → `error` with `error.type: "invalid_request_error"`,
  `error.code: "unsupported_operation"`, `error.event_id` set to the client event's `event_id`.
- A field the model cannot honour → `error` with `code: "unsupported_parameter"`, `error.param` set
  to the field's path; the rest of the `session.update` still applies.
- A change to a locked field → `error` with `code: "locked_by_credential"`, `param` set; the rest of
  the update still applies.
- `session.updated` always carries the **effective** values, so a silently ignored field cannot
  exist.
- Audio: customer-facing formats are `audio/pcm` (16-bit little-endian mono, 24 kHz, the default),
  `audio/pcmu` and `audio/pcma` (8 kHz G.711). The adapter resamples and converts to whatever the
  engine needs. `audio/opus` over WebSocket is **phase 2** *(user, 2026-12-17)*. Any other format →
  `unsupported_parameter`.

### 5.3 The `capabilities` object

Sent in `session.created.session.capabilities` and returned by `GET /v1/models/{ref}` (ADR-152 §7)
from the same revision record, so the two cannot disagree.

```json
{
  "protocol_version": "2026-12-17",
  "mode": "turn",
  "supports_barge_in": true,
  "supports_audio_truncate": false,
  "supports_response_cancel": true,
  "supports_session_resume": false,
  "supports_text_input": true,
  "supports_input_transcription": true,
  "tool_mode": "none",
  "turn_detection": ["server_vad", "semantic_vad", null],
  "input_formats": ["audio/pcm", "audio/pcmu", "audio/pcma"],
  "output_formats": ["audio/pcm", "audio/pcmu", "audio/pcma"],
  "voices": ["Chelsie", "Ethan"],
  "max_session_seconds": 3600,
  "idle_timeout_seconds": 120,
  "first_event_timeout_seconds": 10
}
```

| Field | Values |
|---|---|
| `protocol_version` | Date of the adapter contract the revision was built against. Bumps on any breaking adapter change. |
| `mode` | `turn` or `duplex`. |
| `tool_mode` | `none`, `function` (function tools; audio already spoken before a call cannot be withdrawn), `function_partial` (documented gaps in the conformance table). |
| `turn_detection` | The `turn_detection.type` values accepted; `null` means manual commit is allowed. Duplex models list only `"semafore_model"`. |
| `max_session_seconds` etc. | The limits that apply to *this* session (after grant and app limits), not the global defaults. |

Flag names follow vLLM-Omni's `session.capabilities` where they exist. The adapter may add fields;
clients ignore unknown ones.

### 5.4 Platform events

| Event | Payload | When |
|---|---|---|
| `semafore.session.going_away` | `reason` (`drain`, `max_duration`, `insufficient_credit`, `gateway_shutdown`), `time_left_ms` | On a control message (§9.2). |
| `semafore.credits.low` | `time_left_ms`: estimated time until this session would be cut for credit, at the org's current burn | On a control message (§11.4). |
| `semafore.latency` | `response_id`, `first_audio_ms` (from the end of user speech, or `response.create`, to the first `response.output_audio.delta`), `turn_ms` | After each `response.done`, measured in the adapter. Informational; never billed. |
| `semafore.warning` | `code`, `message` | Non-fatal notices, e.g. a no-op `input_audio_buffer.commit` on a duplex model. |

All carry `type` and `event_id` like OpenAI server events.

## 6. Full-duplex models

*(User, 2026-12-17: same `/v1/realtime` endpoint; the model decides the mode.)* There is no
`?duplex=` parameter; the revision's `capabilities.mode` decides. Rules the adapter follows for
`mode: "duplex"`:

1. Accepts `session.update` for voice and instructions only before the first audio frame, unless
   the revision's conformance table says otherwise; later changes → `unsupported_parameter`.
2. `turn_detection` other than `{"type": "semafore_model"}` → `unsupported_parameter`; the effective
   value is reported in `session.updated`.
3. `input_audio_buffer.commit` and `response.create` → accepted, no effect, one
   `semafore.warning` (`code: "duplex_no_op"`) per session per event type.
4. `response.cancel` / `conversation.item.truncate` → `unsupported_operation` unless the capability
   flag is true.
5. Continuous output is wrapped in **synthetic** `response.created` / `response.done` pairs, so a
   stock client renders something. A synthetic response closes on the engine's `response.listen` (the
   model chose to stay quiet) or after 30 s of continuous output, whichever comes first. Synthetic
   responses carry `response.metadata.x_semafore_synthetic: true`.
6. Tier-3 events pass through with the pinned vLLM-Omni payloads; where the engine is not vLLM-Omni
   the adapter emits the same shapes or none.
7. The model page and docs say plainly: a stock OpenAI client gets "talk and listen", not the full
   duplex experience; the Semafore JS SDK and playground handle tier 3. WebRTC is recommended for
   duplex (echo cancellation, loss handling).

A separate `/v1/live` endpoint stays a later option if OpenAI's GPT-Live schema becomes the norm.

## 7. Errors

### 7.1 Before the session (HTTP)

The `/v1/realtime*` routes answer with OpenAI's error shape so the SDKs surface the message:

```json
{ "error": { "type": "invalid_request_error", "code": "model_not_found", "message": "…", "param": "model" } }
```

| HTTP | `code` | When |
|---|---|---|
| 400 | `invalid_model` | `model` missing or not a valid ref (§3). |
| 400 | `invalid_value`, `unsupported_parameter` | A `client_secrets` field out of range or unknown. |
| 401 | `invalid_api_key` | No valid key, or a key without `models:invoke`. |
| 401 | `invalid_grant` | Grant unknown, expired, revoked or already used. |
| 401 | `api_key_in_browser` | An API key in a subprotocol element. |
| 402 | `insufficient_credit` | The payer's balance doesn't cover 60 s at the model's price (§11.3). Same code as Model APIs (`/errors#insufficient_credit`). |
| 402 | `spend_limit_reached` | The org's month-to-date spend has reached its monthly limit. Same code as Model APIs. |
| 403 | `model_not_licensed_for_api` | A non-commercial (or not yet reviewed) model with an API key or API grant (ADR-152 §5). |
| 403 | `model_playground_only` | A preview moved to playground and benchmarks only by its 30-day cost review (ADR-152 §6.4). |
| 404 | `model_not_found` | §3. Also a pinned revision that never existed. |
| 409 | `model_not_realtime` | Own-org app that does not declare the realtime adapter (§9.4). |
| 410 | `model_retired` | A pinned revision past its retirement date; `message` names the replacement. |
| 429 | `concurrency_limit_reached` | The **payer** org is at its realtime session cap (default 20 live sessions, raised on request), or a playground user already has a live session (limit 1) *(user, 2026-12-17)*. `Retry-After` set. |
| 429 | `queue_full` | Existing per-app waiter limit (`ErrQueueFull`). `Retry-After` set. |
| 503 | `capacity_busy`, `capacity_starting` | No replica slot (ADR-090). `Retry-After` from the refusal. |
| 503 | `overloaded` | Gateway overload (`appcontrol.ErrOverloaded`). |

**429 vs 503** *(user, 2026-12-17)*. 429 means *you* are over a limit and waiting will not help until
one of your own sessions ends. 503 means *we* have no capacity right now. Today
`writeAdmissionError` already returns 429 for `ErrQueueFull` and `ErrSessionQuota` (org/app held
caps from `app_org_session_limits`) with a fixed `Retry-After: 1`, and 503 with the refusal's
`Retry-After` for capacity. *Correction to Plan 39 §4, which listed 429 caps as wholly new:* only the
**payer-org** cap for caller-pays sessions and the OpenAI-shaped body are new. The optional
admission wait stays as today (`Sema-Max-Wait-Ms` header or `sema_max_wait_ms` query, ADR-090), and
the gateway strips it before forwarding.

### 7.2 During the session (events)

`error` events from the adapter, `type` and `code` as in §5.2, plus `invalid_event` (malformed JSON
or unknown client event type) and `rate_limited` (the client sends faster than real time by more
than 2×; the adapter drops the frame). The session continues after an `error` event.

## 8. Session lifecycle

### 8.1 Limits

*(User, 2026-12-17.)* For catalog models:

| Limit | Value | Enforced by | Ends with |
|---|---|---|---|
| Maximum session | **60 min**; a grant may lower it | gateway timer (exists: `awaitRelayEnd`) | `max_duration` |
| Idle | **120 s** with no **client → server** frame; audio frames count, silence included | gateway timer | `idle_timeout` |
| First event | **10 s** from upgrade to the first client → server frame | gateway timer (new) | `unjoined` |

Change from today: the existing idle timer resets on traffic **in either direction**. For
`/v1/realtime` sessions it counts **client → server frames only**; otherwise a duplex model's
continuous output would keep an abandoned session alive. All three timers watch frame direction and
timing only — never content.

Dedicated (app-ref) sessions use their app spec's `session.idle_timeout_s` (5–3600) and
`session.max_duration_s` (60–86400), which may exceed the catalog limits *(user: dedicated may raise)*,
plus the 10 s first-event rule.

### 8.2 Drain and going-away

*(User, 2026-12-17.)* **Routine events never cut a live call.** For an alias moving to a new
revision, a revision rollout, scale-in and recycle, the replica stops admitting new sessions and its
existing sessions run to their own end, bounded by their `max_duration` (60 min for catalog
sessions). This is today's replica drain (`draining` slots in `pkg/appcontrol/control.go` admit
nothing new and recycle when `held == 0`); R3 must make sure no routine path adds a deadline to it.
Cost: an old replica can stay up for up to 60 minutes after a rollout or scale-in, and that GPU time is
ours (it shows in cost attribution as the catalog app's cost).

Only the adapter can insert an event into the stream. Before the gateway ends a session for a reason
it can predict, it sends a control message (§9.2) and the adapter emits
`semafore.session.going_away`:

| Reason | Sent | Then |
|---|---|---|
| `max_duration` | 60 s before the limit (or at half the session length if that is under 2 min) | gateway closes at the limit |
| `drain` | **urgent events only**: host failure in progress, a security patch, an operator force-drain | gateway closes **120 s** later (never later than `max_duration`) |
| `gateway_shutdown` | when the gateway starts its shutdown drain (ADR-094) | as ADR-094 |
| `insufficient_credit` | when the payer's balance is about to cross its floor, or the session's spend cap is about to be reached (§11.4) | gateway closes at that point |

Operator force-drain is a new operator action (R3) on a replica or a revision; it is the only way an
operator ends live catalog calls early, apart from ending one session (ADR-075).

### 8.3 Typed end reasons

The close code and reason text sent to the client match the `end_reason` recorded on `app_sessions`
(migration 0004). *Correction to Plan 39 §3.5:* most reasons already exist (`endReasons`,
`pkg/gateway/app_metrics.go`; the [close codes page](../../docs-site/src/pages/close-codes.mdx)); the
plan's `client_closed` is today's `closed` / `client_disconnected`, and its plural
`insufficient_credits` is aligned with the existing `insufficient_credit` error code.

| End reason | Close code to client | Status | Charged? (catalog) |
|---|---|---|---|
| `closed` | the closer's own code, passed through | exists | yes |
| `client_disconnected` | — (client gone) | exists | yes |
| `max_duration` | 1008 | exists | yes |
| `idle_timeout` | 1008 | exists | yes |
| `ended_by_org` | 1000 | exists (ADR-075) | yes |
| `gateway_shutdown` | 1001 | exists | yes, to the last vouched moment |
| `upstream_disconnected`, `replica_lost`, `gateway_lost`, `authority_lost` | 1014 / 1011 | exist | yes, to the last vouched moment |
| `insufficient_credit` | 1008 | **new** | yes, up to the close |
| `drain` | 1001 | **new** | yes |
| `model_error` | 1011 | **new** | yes, unless before `session.created` |
| `unjoined` | 1008 | **new** | **no** |

`model_error` is how the adapter says the engine failed: it closes the upstream with code 1011 and
reason `model_error`. Today the gateway forwards the code and reason but records the release as
`upstream_disconnected` (`peerClose`); for apps that declare the adapter (§9.4) it records the
upstream reason when it is one of `model_error`, `unjoined`.

### 8.4 Resume

Only where `capabilities.supports_session_resume` is true, through the existing resident resume
routes (`/v1/apps/{app}/sessions/{session}/resume`, ADR-077; WebRTC ADR-078) and their 30-second
same-replica window. No `/v1/realtime` resume route is added in this ADR. Otherwise the documented
path is a new session with history replayed by `conversation.item.create`. Neither pilot supports
resume (report's conformance table).

## 9. Gateway ↔ container contract

The gateway stays payload-blind: it never parses a frame and never injects one. Everything it must
tell the adapter goes **out of band**: claims in a header at attach, then control messages over
HTTP. Everything is advisory to the adapter; **enforcement never depends on delivery**. The gateway
closes on its own clock whether or not the adapter heard.

### 9.1 Attach: grant claims

On the upstream WebSocket dial (and on the WebRTC signaling dial, §10) the gateway adds:

| Header | Value |
|---|---|
| `Semafore-Session-Claims` | base64url (no padding) of the JSON below, at most 16 KiB encoded |
| `Semafore-Control-Token` | 32 random bytes, hex; per session; proves control messages (§9.2) |

The gateway removes any client-supplied header with these names (today's dial builds headers afresh;
R3 keeps it so and adds a test).

```json
{
  "v": 1,
  "session_id": "4b1c…(32 hex)",
  "model_ref": "qwen/qwen3-omni",
  "resolved_model": "qwen/qwen3-omni@2026-12-17",
  "credential": "api_key",
  "purpose": "api",
  "end_user_id": "user-1234",
  "transport": "websocket",
  "limits": {
    "max_session_seconds": 600,
    "idle_timeout_seconds": 120,
    "first_event_timeout_seconds": 10,
    "ends_at": "2026-12-17T21:10:00Z"
  },
  "preset": { "instructions": "…", "audio": { "output": { "voice": "Chelsie" } } },
  "locked": ["model", "max_session_seconds", "max_spend_micros", "instructions", "audio.output.voice"],
  "billing": { "metered": true }
}
```

| Field | Notes |
|---|---|
| `credential` | `api_key`, `grant` or `playground`. |
| `resolved_model` | Equals `model_ref` for app refs. |
| `preset`, `locked` | Empty for API-key sessions. The adapter applies `preset` before `session.created` and enforces `locked` (§5.2). A `client_secrets` preset that would make the header exceed 16 KiB is refused at mint (`400 invalid_value`, `param: "session"`). |
| `billing.metered` | Informational: whether the session is charged per second. The container never bills. |

Not sent: org ids, key ids, prices, credit balances.

### 9.2 Control messages

`POST /_semafore/v1/control` on the replica, through the same ingress transport the gateway uses to
reach the replica (ingress replica and generation headers, as `dialUpstream` sets them), with
`Semafore-Control-Token` and `Content-Type: application/json`. The adapter's HTTP server reserves
the `/_semafore/` path prefix. Reply `204`; `404` for an unknown session; anything else is logged
and ignored.

```json
{ "v": 1, "message_id": "c_…", "session_id": "4b1c…", "type": "going_away",
  "reason": "drain", "deadline": "2026-12-17T20:52:00Z", "time_left_ms": 120000 }
```

| `type` | Fields | Adapter does |
|---|---|---|
| `going_away` | `reason` (§8.2), `deadline`, `time_left_ms` | emits `semafore.session.going_away` |
| `credits_low` | `time_left_ms` (§5.4) | emits `semafore.credits.low` |
| `ending` | `reason` | optional courtesy, sent just before the gateway closes; the adapter may flush and log |

Delivery: at most 3 attempts within `min(2 s, time left)`, same `message_id` (the adapter
de-duplicates). No ordering guarantee beyond per-session monotonic `message_id`s.

### 9.3 Container → gateway

No new channel. The adapter ends a session by closing its WebSocket with a code and reason
(§8.3). It never reports usage or duration; the gateway's clock is the only bill (§11.1).

### 9.4 Opt-in declaration

ADR-056 rule 4 (no model or protocol names in base-tier code) holds: the gateway knows only that
**an app declares** it speaks the realtime adapter contract. R3 adds one app-spec field,
`session.realtime_adapter: "2026-12-17"` (the `protocol_version` it implements). Only such apps are
reachable through `/v1/realtime`, receive claims and control messages, and get the
client-direction idle rule. Every other app is untouched.

## 10. WebRTC: `/v1/realtime/calls`

The existing WebRTC flow is two steps: `POST /v1/apps/{app}/webrtc-sessions` (grant → session id,
attach ticket, ICE configuration) then a signaling WebSocket the gateway relays to the app, which
owns signaling and media (ADR-078). Today's create route refuses any query string. `/calls` is a new
route that does both steps in one request:

1. Admit with the bearer grant and `?model=` (resolved as §3), exactly as the create route admits.
2. Dial the signaling WebSocket to the app with the claims headers (`transport: "webrtc"`), send the
   request body (the SDP offer, opaque, at most 64 KiB) as **one** text frame, and return the app's
   **first** frame as the `201` body with `Content-Type: application/sdp` and
   `Location: /v1/realtime/calls/{session_id}`. The gateway does not parse either.
3. The gateway **keeps the signaling socket open** for the session's life. Its close ends the
   session, exactly as today; limits, control messages and end reasons apply unchanged.

The adapter's signaling protocol for `/calls` is: first frame in = SDP offer, first frame out =
SDP answer, then app-defined (ICE trickle is not used; the answer carries gathered candidates).
JSON events travel on a data channel named `oai-events`, as OpenAI's.

ICE servers *(user, 2026-12-17)*: `client_secrets` returns short-lived TURN credentials in
`x_semafore.ice_servers` (§4.2), and the Semafore JS SDK and playground pass them to
`RTCPeerConnection`. Stock OpenAI browser code ignores the field and connects with direct ICE only;
the docs recommend the Semafore SDK for strict networks (corporate firewalls, symmetric NAT).

Billing for `/calls` starts when the `201` answer is returned (the gateway cannot see the data
channel). A session the adapter ends as `unjoined` (no data channel within 10 s) is not charged.

## 11. Billing

*(User, 2026-12-17: per connected second from `session.created`; silence at full rate.)*

### 11.1 The clock

- **Start (`billable_from`)**: the moment the gateway relays the **first upstream → client frame**
  (WebSocket), which §5.1 guarantees is `session.created`; for `/calls`, when the SDP answer is
  returned. Queueing, cold start, warm-up and failed setup are free. New column on `app_sessions`.
- **End**: the session's `ended_at`, as recorded today, including the "last moment the platform could
  vouch for it" rule for gateway or replica loss (close-codes page, Billing note).
- **Charged seconds** = `floor((ended_at − billable_from) / 1 s)`. No minimum. Silence at full rate.
- **Amount (micro-USD)** = `floor(seconds × price_micros_per_minute / 60)`, with
  `price_micros_per_minute` frozen from the revision's price onto the session at admission (ADR-152 §6).
- The bill comes from the gateway's clock and the session record, **never from the container**.
- Not charged: sessions ending `unjoined`, sessions with no `billable_from`.

This is a separate number from today's usage metering (`app_usage`), which Plan 39 B1 now starts at
dispatch to the replica and which feeds cost attribution. Billing starts later (at
`session.created`) so the customer never pays for our setup.

### 11.2 Two credit regimes

*(User, 2026-12-17: the Twilio and OpenAI pattern; no credit holds for paying orgs.)*

| | **Paying org** | **Strict org** |
|---|---|---|
| Who | At least one successful paid top-up (a `credit` entry from a confirmed Stripe payment) | Never paid: free credits only (e.g. playground users) |
| Hold at admission | **None** | Yes: `min(available, max_session price, max_spend_micros)` |
| Balance may go negative | Yes, to the **floor of −$25** per org | Never |
| A negative balance | Is taken from the next top-up (a top-up simply adds to the balance) | — |
| Session cut for credit | When the balance would cross the floor | When the session's hold is used up |

R4 records the regime on the account: `first_paid_at` on `app_org_credit_accounts`, set in the same
transaction as the first Stripe credit (the `GrantCredit` path for `stripe:` refs). An org becomes
paying at that moment, including for sessions already running.

### 11.3 Admission

At admission, after resolution and before dialing the replica, one read under the payer's account row
lock:

```
available = balance − held                       ; held = Model API holds, plus strict session holds
refuse 402 insufficient_credit if available < price of 60 s   (so always at zero or below)
refuse 402 spend_limit_reached  if month_spent (+ holds) ≥ monthly_limit_micros
strict org only: place hold = min(available, price × max_session_seconds / 60, max_spend_micros)
```

The session freezes its price (`price_micros_per_minute`) and records `payer_org_id` and the regime.

### 11.4 Accrual: the gateway's balance view

The gateway needs a balance view mid-session without reading payloads or polling hard. It gets one
from **periodic accrual**: every **60 s** of connected time, the gateway holding a metered session
runs one short transaction under the payer's account row lock that:

1. computes `due = floor(cum_seconds × price_per_minute / 60) − session.charged_micros`, where
   `cum_seconds` is connected seconds since `billable_from` on the gateway's clock;
2. inserts one `app_org_credit_entries` charge row of `due` with
   `ref = 'session:<session_id>:<cum_seconds>'` (the existing `(org_id, ref) WHERE ref <> ''` unique
   index makes a retried accrual a no-op), and only if the insert happened, subtracts `due` from the
   balance (and from the strict hold) and adds it to `app_sessions.charged_micros`;
3. returns the new **balance** and the org's **burn** = the sum of `price_micros_per_minute` over the
   payer's live metered sessions (an indexed read on `payer_org_id` of live sessions).

Cost: one small write per live session per minute; at the default 20 sessions per org, 20 a minute.
The bill is still the gateway's clock: accrual only moves money earlier, and the per-session total
is exact because every step charges the difference of a cumulative floor.

After each accrual the gateway decides locally, with no further read:

| Regime | Condition | Gateway does |
|---|---|---|
| Paying | `balance < 5 × burn` (under about 5 minutes of the org's current realtime burn) | control `credits_low` once (re-armed if the balance recovers) |
| Paying | the balance would reach the floor before the next accrual + 10 s, at the current burn | control `going_away` (`insufficient_credit`, `time_left_ms` = time to the floor, at least 10 s), then close at that time with 1008 `insufficient_credit` |
| Strict | the hold covers less than 5 minutes more (or at admission, if it never covered 5 min) | control `credits_low` |
| Strict | hold exhausted − 10 s (exact: hold, price and clock are known) | control `going_away` (`insufficient_credit`), then close when the hold is used up |
| Any | the session's own charge would reach `max_spend_micros` | same `going_away` then close, reason `insufficient_credit` |

Every gateway holding sessions of one org reaches the same decision from the same balance. A
paying org at or below zero admits no new sessions, so its burn can only fall once negative; the
floor can be overshot only by the seconds between a session's last accrual and its close (R4 bounds
it in a test). Model API requests keep requiring available credit (`ReserveCredit`), so a negative
balance also stops them.

### 11.5 Settlement and "caller pays, owner runs"

At session end the remaining difference is charged in one more accrual with
`ref = 'session:<session_id>:end'`, and a strict hold's remainder is released. If the gateway is lost,
the directory's session-end path runs the same final accrual from the session record (`ended_at`,
"last moment the platform could vouch for it"), with the same ref, so the bill is identical and
charged once. Today's `releaseExpiredHolds` releases expired holds as `not_charged`; R4 must make
strict session holds settle through this path instead, and `settleHold`'s all-or-nothing charge is
not used for sessions.

A catalog session is **admitted against the Semafore org's app** (the owner: capacity, replica
caps, the app's own session limits) and **charged to the caller's org** (the payer). GPU cost stays
attributed to the Semafore org by cost attribution (migration 0065, ADR-108), so revenue (session
charges) minus cost per catalog model is readable. Sessions gain `payer_org_id`; payer-org caps
(`concurrency_limit_reached`, default **20** live sessions per paying org, raised on request; the
playground allows **1** per user) count live sessions by payer across all owners *(user, 2026-12-17)*.

### 11.6 Auto-recharge (design only)

*(User, 2026-12-17: offer it; build after Stripe test mode, Plan 39 B7 / gate Q05.)* An owner or
admin sets `auto_recharge_threshold_micros` and `auto_recharge_amount_micros` on the account. When
an accrual (or any charge) leaves a paying org's balance below the threshold, the ledger writes one
outbox event `billing.auto_recharge` (at most one in flight per org, idempotency key
`autorecharge:<org>:<n>`), and a worker creates an off-session Stripe payment for the amount with
the payment method saved at a previous Checkout (`setup_future_usage: off_session`). The credit is
added only when Stripe confirms, through the existing `stripe:` credit path. A failed charge disables
auto-recharge and notifies owners. Nothing in sessions waits on it.

### 11.7 Shared ledger mechanism with dedicated billing (for R4)

B8 (`docs/plan/39-b8-dedicated-billing.md` §9, owned by another session; not edited here) charges
GPU-seconds with 10-minute holds, a low-credit warning at 30 minutes of burn and a 15-minute grace at
zero balance; its in-progress migration (0107) already lets the balance go negative and meters in
60 s ticks with `compute:` refs. Proposal for R4, to be agreed with B8's owner: **one accrual
mechanism and one overdraft policy per org.** Compute ticks and session accruals are the same kind of
operation (a cumulative-difference charge with an idempotent ref, every 60 s, under the account row
lock); paying orgs drop compute holds as sessions do; one floor per org, `−max($25, 15 minutes of the
org's total burn)`, replaces the separate grace; one low-credit rule on total burn; strict orgs keep
holds for both. Until agreed, each path keeps its own rule.

### 11.8 Free credits

Each new **verified account** receives **$5** of free credit, once *(user, 2026-12-17)*, granted to the
org the account creates or joins first, with `GrantCredit` and `ref = 'promo:signup:<user_id>'`.
Since the existing ref index is unique per org only, R4 adds a check that a user's signup grant
exists at most once across all orgs. Such an org is strict until its first paid top-up.

### 11.9 Dedicated and own apps

Sessions on app refs are **not** charged per second, take no hold and write no accruals: the owner
pays per GPU-second of replica time (B8 §9: every customer GPU app, ready to release). Their sessions
are still metered.

### 11.10 Playground

Same rules, charged to the user's org credit; an org that only has the free $5 is strict.

## 12. Legacy `/v1/realtime/{session}`

Two binaries mount an older route with the same prefix: `cmd/sema-gateway/main.go` mounts
`/v1/realtime/{session}` (`gateway.NewTerminus`, the Plan 02 terminus), and `cmd/sema-cp` builds the
same terminus and serves it through `pkg/sessions/http.go`'s `/v1/realtime/` prefix. Neither is
mounted by `sema-app`, which serves prod. They do not collide in prod, but a reader of the code
would. Decision: R3 renames the legacy prefix to `/v1/legacy-realtime/{session}` in both binaries in
the same change that adds `/v1/realtime`, and the public docs list only the new route.

## 13. Consequences

- Each new model costs an adapter configuration and a conformance run, not gateway code.
- The gateway gains: a resolver, three routes, client-direction idle and first-event timers, a
  billing start mark, claims headers, control POSTs, typed recording of two upstream reasons, and
  payer-org caps. None of it names a model, engine or event.
- The adapter is a new trust boundary for **locked fields**: a buggy adapter can let a browser change
  a locked instruction. It cannot change the model, the session length or the spend, which the
  gateway enforces.
- Usage (`app_usage`) and billing (`billable_from`) are different clocks by design.
- Paying orgs can owe up to $25 (plus a bounded overshoot) that a card may never pay; that is the
  price of never cutting a call on a routine balance dip.
- Routine drains keep old replicas up to 60 minutes after a rollout or scale-in, at our GPU cost.
- `sema_admit_v2` is required (ADR-139).

### What R2, R3 and R4 test

| Piece | Must show |
|---|---|
| R2 | Stock OpenAI Python and JS SDKs connect to the CPU fake unchanged; `session.created` is always the first frame; every §5.2 rule; locked-field refusal; duplex rules §6; control messages produce the right events; claims applied before `session.created`. |
| R3 | Wrong-org app name → `model_not_found` (same body as an unknown name); `api_key_in_browser`; first-event, client-direction idle and max timers; 429 vs 503 bodies; claims header stripped from client input; payload-blind check (no frame parsed: the relay path imports no JSON decoder); `/calls` one-shot; legacy route renamed. |
| R4 | Paying vs strict regime from `first_paid_at`; admission refusal at ≤ 60 s of credit; accrual every 60 s with exact cumulative totals and idempotent `session:<id>:<cum_seconds>` refs; low-credit at 5 min of burn; cut-off before the −$25 floor (bounded overshoot) for paying orgs and exactly at hold exhaustion for strict ones; spend cap; final accrual identical from the gateway or the directory after a gateway loss; no charge before `billable_from` or for `unjoined`; strict holds never released free; payer ≠ owner; 20-session payer cap; one $5 signup grant per user. |

## 14. Review decisions (user, 2026-12-17)

The questions this ADR raised were answered by the user and are applied above:

1. **Host**: `api.semafore.app`, with the load balancer routing `/v1/realtime*` to the gateway (§2).
2. **Mint scope**: new `realtime:mint` scope; `models:invoke` keys can still mint (§2).
3. **TURN**: short-lived TURN credentials in `client_secrets.x_semafore.ice_servers`; stock clients
   use direct ICE; docs recommend the Semafore SDK for strict networks (§4.2, §10).
4. **Drain**: routine events never cut a live call; only urgent events use a 120 s `going_away`
   (§8.2).
5. **Holds and credit**: no holds for paying orgs; −$25 floor; low-credit at ~5 minutes of burn;
   auto-recharge designed; strict free-credit orgs; accrual every 60 s as the balance view (§11.2–11.7).
6. **Limits and free credit**: 20 live sessions per paying org by default, 1 per playground user, $5
   free credit per verified account (§7.1, §11.5, §11.8).
7. **Catalog sessions and owner caps** *(orchestrator, 2026-12-17)*: a realtime session paid by an
   org other than the app's owner is exempt from the owner org's own session and duration limits;
   payers are capped per payer org (20) and per playground user (1), and replicas cap GPU use.
