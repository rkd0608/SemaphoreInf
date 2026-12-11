# SDK session primitives for the admitted application

2026-12-11. Implementation contract for the user-selected game session and all models through
Semafore. These are reusable SDK primitives; no application/model-specific platform branches.

- Negotiate `app.events` (`Feature.appEvents` in TypeScript). Python handlers call
  `ctx.publish(topic: str, data: JSON) -> None`; `TaskContext.publish` is fenced on its native
  task state, deadline, originating turn and read dependencies at publication. Responsive tool
  contexts additionally carry their output-generation fence. Context changes remain private.
- Wire: ordinary reliable `ServerFrame` with `type: "app.event"` and payload
  `{topic, data, context_version, generation?}`. It uses the session's native ID, attachment
  epoch, monotonic `server_seq` and existing bounded replay/control-overflow behavior.
  Topics are 1-64 ASCII letters/digits or `._/-`, starting with a letter. JSON payload max16KiB;
  the complete frame must also fit the negotiated control-frame limit. Old clients receive none.
- `semafore.provider.ProviderContext` is a frozen typed value with `session_id`, optional
  `generation` and optional `output_id`. `ChatRequest.context` is populated by the native
  responsive driver. Python speech providers may override
  `synthesize_with_context(text, voice, context)`; the default delegates to existing
  `synthesize(text, voice)`. Native speech requests carry the same context. `ctx.request_context`
  derives it from the actual native session handle, and explicit `Model.complete(...,
  context=ctx.request_context)` supports calls from application handlers/tasks. Standalone calls
  may have no context. These identifiers are attribution/fencing context, never authorization
  credentials, and are not inserted into prompts or built-in remote model request bodies.
- Browser `MicrophoneOptions.onEnded?: () => void` fires once for unexpected audio-track end.
  Explicit `close()` is idempotent and does not notify. `signal?: AbortSignal` cancels opening
  or a live microphone; permission resolving after abort still stops every acquired track.

Required local proof: reducer negotiation/bounds/sequence/replay/fences; driver-to-Python actual
session context and explicit publication; backward-compatible providers; real native extension
tests; TypeScript device-end/explicit-close/abort cleanup. Hosted model/GPU proof remains separate.

The TypeScript runtime exposes equivalent `ctx.publish(topic, data)` and `ctx.requestContext`;
`TaskContext.publish` supplies its native task fence. Browser `app.event` is typed by the client.
Runtime `Supported` offers `app.events` automatically; the client must still negotiate it.
There is no application-specific `Agent(app_events=True)` switch.
