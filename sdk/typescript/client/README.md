# @semafore-inc/client

Browser and Node client for Semafore agents: typed turns, microphone audio, spoken replies
with playback acknowledgement, camera stills, world streams, and WebRTC (direct or through
the Semafore gateway). It works with any agent built on the Semafore Runtime, in Python
(`semafore`) or TypeScript (`@semafore-inc/runtime`).

```ts
import { connectAgent } from "@semafore-inc/client";

const conn = await connectAgent("ws://127.0.0.1:8765/agent");
conn.sendText("What's on the stove?");
console.log(await conn.reply());
conn.close();
```

Over WebRTC: `connectAgentWebRtc(url, { microphone })`. For agents hosted on Semafore,
your backend mints a session grant and the browser calls `connectHostedWebRtc` (and
`resumeHostedWebRtc` after a network drop).

Licensed under Apache-2.0.

## Explicit application events and capture loss

Request `Feature.appEvents` in the session's required/optional feature list to receive ordinary
reliable `app.event` frames: `payload` contains `topic`, `data`, `context_version`, and optional
`generation`. The session envelope supplies native identity, attachment epoch and replay sequence.
Only explicitly published public data is sent; private context is not automatically broadcast.

`Microphone.open(connection, { onEnded, signal })` can report unexpected audio-device loss once.
Explicit `close()` and abort release capture without invoking `onEnded`. Abort during permission
or worklet initialization still stops tracks arriving afterward. Handle opening rejection too.

### Receive bounds and transport

Ordinary event/audio receives are bounded to 128 queued frames and 4 MiB of
UTF-8/binary wire bytes, with a 1 MiB per-frame bound and at most 128
pending `recv()` calls. Overflow closes the connection with code 1009, clears the
queue and rejects reads with `ReceiveOverflowError`; it never silently drops a
reliable event and continues the session. Recover or reattach explicitly according
to your application's replay contract. These bounds describe client buffering,
not exact JavaScript heap consumption. World frames keep their latest-only policy.
A supplied session grant requires `wss://` except for explicit loopback targets;
no-grant development connections remain supported.

On receive overflow, discard this connection's replay cursor. Recover from the last
application-processed sequence or request a runtime snapshot; queued frames may not
have reached the application. The same secure-grant rule applies to WebRTC signaling.
