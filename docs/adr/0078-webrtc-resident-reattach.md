# ADR-078 WebRTC resident reattach

Accepted 2026-11-16 for organization WebRTC revisions that opt in to resident reconnect.

- Use the logical session, exact worker generation, runtime lifecycle commands, and
  30-second grace bound in [ADR-077](0077-websocket-resident-reattach.md). This path
  requires grant admission, mutual TLS to the worker, and a managed TURN relay.
  Application signaling and media negotiation stay app-owned.
- The initial WebRTC admission returns a `resume_grant` in its no-store JSON response.
  After a lost signaling transport the gateway closes its copy loops, confirms revocation
  of the old relay, and requires the runtime to acknowledge detach for the current epoch.
  An uncertain result ends the session and requires recycle. While detached, the original
  worker and usage clock remain held. A worker draining an old revision can still serve
  that pinned session.
- `POST /v1/apps/{app}/webrtc-sessions/{session}/resume` accepts the resume grant in the
  bearer header. One successful claim advances the attachment epoch, rotates the grant,
  and installs a new one-use signaling ticket and relay ID. It returns HTTP 201 with fresh
  ICE credentials and the regular signaling URL. The replacement ticket expires within
  the original reconnect window. The runtime must acknowledge the new epoch before the
  gateway attaches the signaling socket. The browser negotiates a new peer connection.
- HTTP 409 indicates the current attachment has yet to detach, HTTP 401 indicates an
  invalid or spent credential, and HTTP 410 indicates unavailable resident state. The
  original maximum duration and usage identity carry through successful replacement.
- Revocation records closure against the specific relay ID. A revoke that arrives before
  a delayed assignment fences that relay ID, and a delayed revoke cannot close the next
  attachment. A failed or abandoned replacement requires recycle and relay cleanup.

This contract provides same-worker state continuity. Playback acknowledgments and recovery
after worker loss require separate support.
