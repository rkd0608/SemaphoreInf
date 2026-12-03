# Plan 29 D1–D5 — Sema Agent Runtime and SDK contract

2026-12-03 ET. Design proposal under [Plan 29](29-managed-deployment-and-agent-runtime-design.md).
Interface names and numerical budgets are review inputs. SDK implementation remains deferred.

## D1. Workloads and ownership

The customer backend authenticates end users, maps them to deployments and issues session grants.
The client SDK manages attachment, capture, playout, typed events and recovery outcomes. The optional
runtime inside the app container owns perception, conversation context, task scheduling and output
generations. Customer adapters report what their engines can cancel, overlap or recover. Customer
action handlers and the durable executor own external effects. Semafore's gateway and directory own
admission, sessions, attachment epochs, revision pinning and usage. The gateway passes runtime
messages as app payload under the existing transport and opt-in lifecycle controls.
[Black-box contract](../adr/0056-black-box-realtime-app-contract.md).

### Live duplex agent

Deploy a runtime container with microphone audio, interruptible output, a read-only lookup and a
separate `save_preference` action. The browser supplies audio and playout signals. The backend
supplies a grant and verifies confirmation. The adapter streams audio and the lookup runs on a
separate executor. If the engine cannot stop immediately, the runtime still fences superseded
output. Useful output is a current response after interruption and one reconciled saved preference
for the expressly authorized proposal.

```mermaid
sequenceDiagram
    participant C as Client
    participant R as App runtime
    participant L as Read-only lookup
    participant B as Customer backend
    participant A as Durable action executor
    C->>R: Audio and request A
    R->>L: Lookup using context version 1
    R-->>C: Responsive output for generation 1
    C->>R: Interrupt and amend request
    R-->>C: Invalidate generation 1
    L-->>R: Result for version 1
    Note over R: Discard stale result and resolve amended lookup
    R-->>C: Propose saving amended value
    C->>B: Confirm exact proposal as authenticated user
    B->>A: Authorize exact arguments with expiry
    A->>A: Commit execution claim and deliver
    A-->>R: Durable outcome
    R-->>C: Report outcome for current request
```

### Visual assistant

Deploy a container with a camera observation adapter and a reasoning executor. The camera produces
a continuous track. The runtime samples recent frames with a resource budget while interaction
stays responsive. A reasoner captures the versions of visual and conversational data it used.
When the scene changes, the runtime recomputes or asks for clarification. Useful output is tied
to the current object or explicitly states uncertainty after a change. Measure encoding, ingestion
and scheduling latency separately from response time.

```mermaid
sequenceDiagram
    participant C as Camera client
    participant P as Runtime perception
    participant R as Reasoning executor
    C->>P: Frames 42 through 48
    P->>R: Task reads object version 7
    P-->>C: Responsive acknowledgement
    C->>P: New object in frames 49 through 55
    P->>P: Sample latest frame and advance object version to 8
    R-->>P: Result for object version 7
    P->>R: Recompute for version 8 within remaining deadline
    R-->>P: Result about current object
    P-->>C: Current result or clarification on deadline
```

### Existing model server

Deploy the existing image with its app spec, transport and weights. The backend mints a standard
grant and the client uses the app's framing. A later revision can opt into typed events, then add
perception or playback when its adapter supports the contract. Useful output is the app-specific
response correlated with the serving revision. If a fresh replacement is needed, the app may
hydrate a new logical session with its own authorized durable state.
[Reference clients](../../apps/clients/README.md).

```mermaid
sequenceDiagram
    participant B as Customer backend
    participant C as Existing client
    participant G as Gateway
    participant M as Existing model container
    B-->>C: Endpoint and one-use grant
    C->>G: Attach with grant
    G->>M: Admit and proxy to pinned revision
    C->>M: Existing app frames through gateway
    M-->>C: Useful model output
    Note over C,M: Runtime capabilities begin on an opted-in revision
```

## D2. Attachment, media and events

Bind the session to org, app incarnation, serving revision and authenticated client identity.
The backend owns the user mapping. An event-supplied `user_id` conveys no authority. Platform
admission supplies the logical `session_id`. The `attachment_epoch` fences old transport writes.
A runtime owner fence protects runtime and durable action decisions across process turnover.
A monotonically increasing output `generation` invalidates superseded output within a session.
A v1 session has one writing attachment. The serving revision pins its engine adapter, feature
support and parameter bounds at admission.

| Outcome | Contract |
| --- | --- |
| `queued`, `attached`, `ready` | Admission can queue. Attachment means transport authority. Runtime ready means negotiated features and initial context are usable. First useful output is a separate workload assertion. |
| `disconnected`, `reattaching` | Pause output delivery and client writes. Try same-worker resident reattach only if negotiated, with the rotating one-use grant in memory and the original deadline. Detach-in-progress can retry within that bound. Unknown grant rotation is surfaced as uncertain. |
| `resumed` | Confirm the same logical ID and a newer attachment epoch. Restore runtime-confirmed context and any eligible replay cursor. Flush old media and queued playout. Return the retained context and playback boundaries explicitly. |
| `state_lost`, `new_session` | Unavailable resident state, worker loss or expiry ends the old continuity claim. Starting fresh is an explicit application or user decision. Mint a fresh grant; return a different session ID and disclose any authorized durable hydration. Action records remain independently queryable. |
| `ended` | Explicit end invalidates input and reattach. The directory settles usage and begins recycle. The runtime fences new actions and cancels pending work. Committed actions continue reconciliation. Repeating end preserves the existing terminal outcome. |

Application replay is recovery of bounded, retained reliable events. It does not restore engine
memory. Send the last applied server cursor after resident reattach. Return events after that
cursor, or report a gap and supply a scoped snapshot with a replacement cursor. If the runtime
cannot supply it, return `replay_unavailable`. A snapshot includes current task/action status,
context version and output generation. Never blindly replay media or client commands. A repeated
command ID with the same body returns its original outcome within the dedupe window. A changed
body conflicts. Read durable action status before attempting to authorize a possibly executed
action. Worker-loss recovery beyond durable external state is outside the first contract.

### Media and backpressure

Negotiate track IDs, directions, media kinds, codecs, clocks, maximum sizes and feature requirements
before opening tracks. A sender's monotonic timestamp has an explicit time base and is comparable
within a track/attachment. Use receiver time for freshness unless a clock mapping is measured.
Detect gaps and duplicates per track. WebRTC can carry media on tracks and reliable control on an
agreed ordered data channel. The first WebSocket profile carries structured text control and
declares any binary tracks unsupported. Reserve scheduling capacity for reliable control.

- Track `received` at ingress, `processed` when an adapter commits the observation, and
  `generated`, `accepted` and `played` at their own output boundaries. For resident WebSocket
  playback reuse the existing gateway events exactly. Playout ACKs attest to client playout.
  A profile without validated player ACKs reports playout as unknown.
- Each observation has a TTL, byte limit and sampling rule. Visual tracks use bounded recent
  frames and coalesce repeated work. Audio uses a bounded ordered jitter window. Overload may
  produce explicit media gaps or close a track. It cannot silently drop interrupts, confirmations
  or end. A slow control consumer gets an explicit disconnect when its reliable buffer fills and
  can attempt bounded replay. On output invalidation, flush the unplayed portion and report the
  last confirmed playback boundary. Audio that already played remains in history.
- Prototype CPU limits for review are 16 KiB/control frame, 64 control frames or 512 KiB queued
  per direction, two pending visual samples, one sample/second with a two-second age limit,
  and one background task per session. Cap observation bytes, task payloads, replay and task
  runtime independently. Give control overflow a typed error where the channel can still send
  one, otherwise report it on reconnect. Tune model/media and tenant budgets from measurements.

### Proposed wire contract

`runtime.hello` carries supported versions, required/optional features and media profiles.
`runtime.welcome` supplies the chosen version, session/attachment identity, revision and limits.
Unsupported required features fail before user input. Minor versions add optional fields and
skippable events. Reject an unknown required command or incompatible major version with a typed
error. Each reliable server event carries `server_seq`, increasing across confirmed resident
attachments of the same logical session. Retriable client commands use a stable `command_id`.
Media framing has its own track sequence/timestamp. Runtime errors include a stable code, related
event and suggested scope for retry (`same_command`, `after_reattach`, `new_session`, `read_status`,
or `none`). Treat gateway controls as transport authority.

| Direction | Example events |
| --- | --- |
| Client to runtime | `observation.submit`, `interaction.interrupt`, `task.cancel`, `runtime.replay`. A backend channel supplies verified action decisions. |
| Runtime to client | `observation.gap`, `task.status`, `output.delta`, `output.completed`, `output.invalidated`, `action.proposed`, `action.status`, `runtime.snapshot`, `runtime.error`. |
| Existing platform | Admission, signaling, end, resume and optional `playback.output`/`playback.ack` retain existing formats and authority. |

`runtime.hello` is sent over an admitted transport before there is a runtime envelope. The
remaining frames use the identity supplied by `runtime.welcome`. One JSON frame contains one
object, with integer counters scoped to the session or track and stable string IDs. Each
retryable command receives an outcome referring to its command ID. Validating a command against
the current attachment happens before looking up a duplicate. The runtime issues a command
window with an expiry and a bounded number of distinct IDs. Retain their results throughout
that window, including across supported reattachment. Bind each ID to its originating window;
a command under an expired window returns `command_expired` and requires state readback before
any new side effect.

| Payload | Required fields after negotiation |
| --- | --- |
| `observation.submit` | `track_id`, `track_seq`, `captured_at` in track ticks, and bounded profile payload. `observation.gap` reports the track, missing range, and reason. |
| `output.delta` and `output.completed` | `output_id`, `generation`, `context_version`; deltas also carry `chunk_seq` and the negotiated data, while completion records the last covered chunk. Invalidation names the closed and replacement generations. |
| `task.status` | `task_id`, state, originating generation, dependency versions and optional safe failure code. Client display serializes updates with `server_seq`. |
| `action.proposed` and `action.status` | Stable `proposal_id` and `action_id` respectively. Proposal includes schema version, argument digest, expiry and a backend-approved display summary. Status includes effect state, optional safe result and a reason for an unresolved outcome. |
| `runtime.replay` and `runtime.snapshot` | Replay sends `after_server_seq`. Snapshot supplies `through_server_seq`, context version, output generation and scoped task and action summaries. |

Two separate example frames follow.

```json
{
  "v": "1.0", "type": "interaction.interrupt", "session_id": "sess_42",
  "attachment_epoch": 2, "command_window": "cw_8", "command_id": "cmd_56",
  "payload": {"generation": 9}
}
```

```json
{
  "v": "1.0", "type": "output.invalidated", "session_id": "sess_42",
  "attachment_epoch": 2, "server_seq": 104, "reply_to": "cmd_56",
  "payload": {"generation": 9, "next_generation": 10, "reason": "user_interrupt"}
}
```

Current foundations include grant admission and opt-in same-worker reattach for WebSocket and
WebRTC. The Go WebSocket code sends an authorization header and reads the rotating resume grant
from the upgrade. The browser reference uses WebRTC admission and signaling tickets. Use that
browser path for initial media design. Browser WebSocket ticket exchange requires a separate
decision. The runtime events, perception, application replay and durable action authority are new.
[Go resident client](../../pkg/sessionclient/resident.go) · [Browser client](../../apps/clients/webrtc/session.mjs) ·
[WebSocket reattach](../adr/0077-websocket-resident-reattach.md) · [WebRTC reattach](../adr/0078-webrtc-resident-reattach.md) ·
[WebSocket playback accounting](../adr/0079-resident-websocket-playback.md).

## D3. Responsive and slower reasoning

Give responsive generation, perception and background work distinct bounded queues. A serialized
state transition loop processes interrupts, commits observations and accepts results. It schedules
model calls, I/O and tools outside the loop. Each task records the version of the inputs it reads
(for example user intent or a scene object), initiating generation, current owner, deadline and
whether it can survive detach. A new sample only invalidates tasks that used a changed dependency.

```text
queued -> running -> completed -> accepted | obsolete | expired
running -> failed | obsolete | expired
queued or running -> cancelling -> cancelled
```

Cancel fences delivery immediately. Resources stay charged until execution stops or its worker
retires. An interrupt advances generation, flushes queued output, requests engine cancellation
when supported and rejects stale completions. A result crosses generations only after an explicit
check of dependencies, deadline and current owner. Changed inputs discard or recompute the result.
A same-worker reattach can retain explicitly surviving tasks while fencing old transport writes.
Worker loss drops volatile tasks. A replacement can query durable effects with backend authorization.

Where the engine supports overlap, reserve foreground capacity and bound background concurrency.
Otherwise defer slower inference, use a separate executor or return pending status. Handling an
interrupt and producing new model output have separate latency budgets. Measure interruption to
invalidation, last superseded playout, observation age, reasoning result receipt and first useful
post-interrupt output. A delayed deterministic CPU fixture can establish fencing. Model overlap,
preemption and deadline performance require per-adapter and hardware evidence.

## D4. Authorized actions and durable effects

The model proposes an action from registered versioned schemas. The runtime validates canonical
arguments and writes an immutable proposal with schema version, argument digest, dependency versions
and expiry. Customer policy checks the actor, tenant, app incarnation, session and destination. It
either permits the action in a narrowly scoped policy or requests explicit confirmation. Confirm
via the authenticated backend with a one-use decision bound to principal, proposal ID, exact
arguments digest, app/revision scope, policy version and expiry. Changed arguments require a new
proposal. A transport grant conveys no authorization to perform an external effect.

```text
proposed -> awaiting_confirmation -> authorized
proposed -> authorized (explicit scoped policy)
proposed, awaiting_confirmation or authorized -> cancelled
authorized -> executing -> succeeded | failed | unknown
unknown -> succeeded | failed (authoritative reconciliation)
```

Dispatch atomically verifies current intent, owner, policy and expiry, consumes the decision and
records the `executing` claim before making the external call. Intent supersession, revocation and
session-end fences that affect dispatch must be reflected in the same durable authority. During a
state-store outage, effect dispatch waits or fails closed while local output can still be invalidated.
A durable effect key scoped to the
tenant and action record binds the canonical request. The handler receives an immutable validated
request and narrow execution authority. Duplicate delivery uses the same effect key only when
the provider supports safe reuse. The local claim can be unique even at providers that return
ambiguous outcomes. Use separate ledgers for effect status and conversation delivery, so a stale
spoken result can be fenced while durable reconciliation continues.

| Failure or race | Outcome |
| --- | --- |
| End, expiry, revocation or intent change before claim | Atomically fence dispatch and record cancellation with its reason. Invalidate pending confirmation. |
| Revocation or cancellation overlaps claim | Serialize them. After a committed claim, request provider cancellation when supported and report that the effect may have occurred until authoritative confirmation. |
| Reply lost or executor crashes | Prefer authoritative readback. Retry with the same key within the provider's demonstrated idempotency window. Where neither is available, report `unknown` and record a customer reconciliation owner. A new key never substitutes for an ambiguous effect. |
| Runtime or client gone after claim | Keep durable status and provider correlation. Use backend reauthorization to inspect it from a fresh session. No new old-generation output reaches that session. |
| Duplicate or conflicting decisions | One eligible decision can be consumed by the claim. Read the recorded outcome for duplicates and reject mutated payloads. |

Record failure only when the effect was definitely absent or rejected. An executing or unknown
effect survives session close. Record action version, authorization provenance, status, bounded
attempts and provider correlation. Tool handlers declare schema, idempotency and readback separately
from model-facing descriptions. The platform can support a unique local claim. A provider's
execution guarantee requires separate evidence.

## D5. Public API proposals and conformance

Prioritize TypeScript for browser media and UI, and Python for runtime/model authoring and nonbrowser
clients. Retain the Go reference for platform and compatibility checks. API names below are sketches.

```ts
const session = await connectAgent(await backend.newSession(), {
  required: ["task.status", "action.proposal"],
  optional: ["audio.duplex", "resident.reattach"],
});
await session.ready();
await session.attachTrack(micTrack, { profile: "audio.input" });
for await (const event of session.events()) {
  if (event.type === "action.proposed" && await confirmWithUser(event)) {
    await backend.confirmProposal(event.proposalId, event.argumentDigest);
  }
  if (event.type === "session.state_lost") break;
}
await session.closeAttachment();
```

```python
async with connect_agent(await backend.new_session(), required={"text.control"}) as session:
    await session.ready()
    await session.observations.send_text("Use the quieter voice", command_id="request-1")
    async for event in session.events():
        if event.type in {"output.completed", "session.state_lost"}:
            break
    await session.end()

runtime = AgentRuntime(profile=profile, adapter=model_adapter, action_store=durable_store)
runtime.on_observation(handle_observation)
runtime.register_task("lookup_preference", read_only_lookup, max_pending=1)
runtime.register_action(save_preference_schema, policy=confirm_exact_value,
                        executor=save_preference, reconciliation=read_preference_write)
serve(runtime, port=8080)
```

Connect obtains a transport attachment. `ready` waits for runtime negotiation/readiness. `events`
yields typed events and lifecycle outcomes. `end` calls the authorized backend end path. App server
credentials stay in the customer backend. `closeAttachment` closes only the transport and reports
the applicable reattach or terminal outcome. Existing apps can continue to use their own framing.

| Capability | Existing foundation | First build proposal | Later evidence |
| --- | --- | --- | --- |
| Grant, admission, pinning, end | Go/CLI and browser reference clients | Reuse in a Python WebSocket text client | Independent end-to-end developer journey |
| Resident and played prefix | Opt-in resident reattach and tagged WebSocket playback | Exercise explicit loss; resident replay follows the initial lifecycle check | Deliberate disconnect, real playout and worker-loss qualification |
| Perception | App-owned frames and transport | Text and versioned synthetic visual samples with bounded processing | Real camera/audio pacing, overload and codec evidence |
| Responsive and background | Engine-specific execution | Delayed CPU fixture proving foreground fencing | Model-specific overlap/cancellation and latency |
| Authorized effects | Customer tool endpoints | One durable fake provider with authorization, dedupe and ambiguity | Verified provider readback and policy integration |
| Opaque transport | Existing pass-through | Exercise original payloads and usage joins with a reference client | Hosted compatibility and useful-output qualification under M5 |

Correlate traces by tenant, app incarnation, revision, session, attachment, runtime owner,
generation, track, task and action IDs. Aggregate drop counts, queue pressure, latency, readiness
and effect outcomes. Separate audit and replay retention. Default traces omit raw media,
transcripts, action arguments, grants and secrets. Durable execution inputs and results, where
needed, require encrypted storage and authorized readers. Scope replay to the tenant and session.
Apply org and app limits to buffered bytes, task occupancy, concurrent effects and retained records.
Unknown effects stay visible until explicit reconciliation or deliberate archive policy.

Use the platform metered session join and each workload's useful-output/quality criteria to
classify successful session-minutes. Report connected time, successful minutes and unclassified
intervals separately. Record timestamp semantics across capture, perception, task scheduling,
generation and player receipt. A connection or stale result cannot stand in for useful output.

| Conformance case | Acceptance oracle |
| --- | --- |
| Interruption during slow result or active output | No superseded output enters current playback after invalidation. Remaining work stays accounted for. Current task provides useful output. |
| Visual floods and slow control consumer | Memory stays bounded, drops/gaps are visible, and stale observations cannot enter current context. |
| Negotiation, duplicate command and stale epoch | Required version refusal is explicit, optional extension is skippable and duplicates return the same outcome without repeating work. Old attachment writes are refused. |
| Resident attach, replay gap and worker loss | Confirmed reattach advances epoch, unavailable replay is explicit, and fresh session after worker loss has a distinct ID. |
| Action arguments changed, expired, revoked or reply lost | Only the bound action executes. Confirmed result matches the fake provider. Unavailable readback remains visibly unknown. |
| Rollout and end during interaction | Existing session stays pinned. New sessions join the expected revision and usage row. End prevents new work while committed effects can reconcile. |
| Opaque app without runtime features | Reference client serves expected payload via the base contract and records existing usage attribution. |

The first build proposal is a local CPU customer container and a Python client with structured
WebSocket control, a deterministic stale-result fixture, one fake durable effect provider and an
opaque app compatibility control. Inject faults at dispatch, after an effect, and around transport
disconnect. Real media and the browser package follow review of signaling, data channel and playout.
Remaining review choices are the action store and retention window, confirmation and delegation
policy, browser credential exchange beyond WebRTC, media codec/time bases, server-event replay
retention and per-adapter concurrency limits. Choose the initial implementation scope before freezing
public symbols.
