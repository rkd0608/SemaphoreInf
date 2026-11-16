# Session reference clients

Both clients take a fresh, one-use session grant from your backend. The backend uses its
app-bound `sessions:mint` key to call `session grant`. The gateway, app name and grant must
refer to the same deployed organization app. Use HTTPS or WSS for hosted sessions.

## WebSocket echo

From the repository root, run the example against a deployed text echo app. Set `SEMA_API_URL`
to the control API origin and `SEMA_API_KEY` to the app's minting key for the grant command.

```sh
grant=$(sema-app session grant --org "$ORG" --app echo --output json | jq -er '.data.token')
SEMA_SESSION_GRANT="$grant" go run ./apps/clients/websocket \
  --url "wss://$GATEWAY/v1/apps/echo/sessions" --once
unset grant
```

The JSON lines include `ready` with the session ID and `echo_received` after the expected
reply. Omit `--once` to keep reading until disconnect. You can end that session from another
terminal with `session end`. For one fresh attempt after an unexpected close, supply a second
fresh grant in `SEMA_RECONNECT_GRANT`. The client emits `reconnecting`, then `state_lost` and
`ready` with the replacement session ID if the connection succeeds. Use the Go
[`sessionclient`](../../pkg/sessionclient/websocket.go) package with your app's frame format.

For an organization app that opts into resident reconnect, use
[`DialResidentWebSocket` and `ResumeResidentWebSocket`](../../pkg/sessionclient/resident.go).
Keep the returned resume credential in memory and use the authorized gateway's normal
session endpoint when requesting a replacement. The client helper derives the resume route.
HTTP 409 means the original attachment has yet to detach. Retry within the reconnect window.
HTTP 410 means the state is unavailable. The app's runtime contract is documented in
[ADR-077](../../docs/adr/0077-websocket-resident-reattach.md).

For a revision with `session.playback_accounting`, acknowledge the contiguous output
range after your player plays it. Send a text WebSocket message such as
`{"type":"playback.ack","attachment_epoch":1,"chunk_start_seq":1,"chunk_end_seq":1}`.
Use the epoch and sequence from the `playback.output` event. The gateway passes the
accepted and played prefixes to the runtime at detach so it can discard unplayed
output before resuming. [ADR-079](../../docs/adr/0079-resident-websocket-playback.md)

## Browser WebRTC video

Serve the example from an origin the gateway allows. For a loopback test, add
`http://127.0.0.1:8088` to the gateway's `--allowed-origins` and run this from the repository root.

```sh
python3 -m http.server --bind 127.0.0.1 --directory apps/clients/webrtc 8088
```

Open `http://127.0.0.1:8088` and enter the gateway origin, the WebRTC app name and a fresh
grant. The example app is the [CPU video fixture](../fixtures/webrtc-media/main.go). Wait for
red video, then select **Switch video color** to turn it blue through the data channel.
**Reconnect** uses another fresh grant and reports a new session. The page clears the grant
field when used. An app can import [`connectWebRTC`](webrtc/session.mjs) and supply its own
peer configuration, signaling and definition of useful output. `ready` reports a connected
peer. Transient ICE interruption can recover on the same peer. Confirmed authority loss and
successful fresh replacement report `state_lost`.

For a WebRTC revision that opts in to resident reconnect, keep the returned `resumeGrant`
in memory. After an unexpected signaling loss, call `connectWebRTC` with
`previousSessionID` and `resumeGrant` in place of a fresh `grant`. You can use a different
authorized gateway. Use the returned grant for any later reconnect. HTTP 409 means the
previous attachment is still closing. HTTP 410 reports `state_lost`.
[ADR-078](../../docs/adr/0078-webrtc-resident-reattach.md)
