# ADR-077 WebSocket resident reattach

Accepted 2026-11-15 for the first local CORE-04 transport path.

- An organization WebSocket revision opts in with `session.resident_reconnect` and
  `recycle: restart_after_session`. It uses grants and a prepared worker's mutual-TLS
  ingress. Ordinary app connections keep their existing pass-through and release path.
- The directory holds one logical session and usage clock. Migration 0049 records the
  attachment epoch, original maximum expiry, detached deadline, pending reattach deadline,
  and the hash of the current resume grant. Confirmed detach retains the slot for up to
  30 seconds, bounded by the original maximum expiry. Once detached it can outlive the
  admitting gateway's epoch. Worker loss settles the logical session as `replica_lost`.
- The gateway calls `POST /_semaphore/resident/v1` through worker ingress with
  `action`, `session_id` and `attachment_epoch`. The runtime echoes the command after
  applying `start`, `detach`, `reattach` or `end`. The runtime must stop writes from the
  old attachment before acknowledging detach, retain its state for reattach, and reject
  stale attachment epochs. End can arrive more than once when gateways reconcile.
  On the data WebSocket the ingress supplies `X-Semaphore-Resident-Session` and
  `X-Semaphore-Resident-Attachment`. Client authorization and resume credentials stay
  on the client-facing connection.
- Only abnormal client transport loss can enter grace. An absent or mismatched detach
  receipt leads to terminal settlement and a required recycle. Explicit end or expiry
  can be reconciled through another live gateway. Usage ends at the request time or grace
  deadline, whichever occurs first, and settlement starts recycle. An unavailable end
  receipt also requires recycle.
- A successful upgrade returns the one-use resume grant in `X-Semaphore-Resume-Grant`
  with `Cache-Control: no-store`. The client presents it as the bearer credential on
  `/v1/apps/{app}/sessions/{session}/resume`. The directory consumes it and advances the
  attachment epoch atomically. A replacement uses the original worker generation and
  holds the original lifetime bound. A successful replacement returns a rotated grant.
  A request before detach receives 409. A valid grant for unavailable state receives 410.
  An invalid or spent credential receives 401. Pausing new admissions allows a previously
  admitted resident session to reattach.

This contract covers opaque WebSocket frames. [ADR-078](0078-webrtc-resident-reattach.md)
extends it to WebRTC with attachment-scoped TURN. Playback delivery accounting remains in CORE-04.
