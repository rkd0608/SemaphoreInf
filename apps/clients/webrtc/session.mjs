const lostReasons = new Set(["authority_lost", "gateway_lost", "replica_lost", "resident_reattach_unconfirmed"]);

export function signalingOutcome({code, reason}) {
  if (code === 1011 && lostReasons.has(reason)) return {state: "state_lost", reason};
  if (code === 1000) return {state: "disconnected", reason: reason === "ended_by_org" ? reason : "closed"};
  if (code === 1001 && reason === "gateway_shutdown") return {state: "disconnected", reason};
  if (code === 1008 && (reason === "idle_timeout" || reason === "max_duration")) return {state: "disconnected", reason};
  return {state: "disconnected", reason: "connection_lost"};
}

// Wait for a condition or event within the caller's handshake deadline.
export function waitFor(target, name, check, signal) {
  return new Promise((resolve, reject) => {
    const cleanup = () => {
      target.removeEventListener(name, changed);
      signal.removeEventListener("abort", aborted);
    };
    const changed = event => {
      try {
        const value = check(event);
        if (value) {
          cleanup();
          resolve(value);
        }
      } catch (error) {
        cleanup();
        reject(error);
      }
    };
    const aborted = () => {
      cleanup();
      reject(signal.reason);
    };
    if (signal.aborted) {
      aborted();
      return;
    }
    signal.addEventListener("abort", aborted, {once: true});
    target.addEventListener(name, changed);
    changed();
  });
}

function gatewayOrigin(gateway) {
  const url = new URL(gateway);
  const loopback = /^(127\.\d+\.\d+\.\d+|\[::1\])$/.test(url.hostname);
  if ((url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) ||
      url.username || url.password || url.href !== url.origin + "/") {
    throw new Error("use an HTTPS or numeric loopback gateway origin");
  }
  return url;
}

// Signaling is app-owned. configurePeer and negotiate implement only the app's protocol.
// A resident resume grant uses the existing session ID. A fresh grant starts a new session.
export async function connectWebRTC({gateway, app, grant, previousSessionID, resumeGrant, configurePeer, negotiate,
  onState = () => {}, onAdmitted = () => {}, onSignalingOpen = () => {}, signal, handshakeMs = 25_000}) {
  if (previousSessionID) onState({state: "reconnecting", sessionID: previousSessionID});
  const lifetime = new AbortController();
  const signals = [lifetime.signal, AbortSignal.timeout(handshakeMs)];
  if (signal) signals.push(signal);
  const handshake = AbortSignal.any(signals);
  let socket, peer, sessionID;
  let connected = false;
  let state = "";
  function report(outcome) {
    if (state === outcome.state) return;
    state = outcome.state;
    onState({...outcome, sessionID});
  }
  function close(outcome = {state: "disconnected", reason: "closed"}) {
    if (lifetime.signal.aborted) return;
    lifetime.abort();
    socket?.close();
    peer?.close();
    report(outcome);
  }
  signal?.addEventListener("abort", () => close(), {once: true, signal: lifetime.signal});

  let failure = "invalid gateway, app or session grant";
  let admissionStatus, retryAfterSeconds, refusalCode, refusedSessionID;
  const resuming = resumeGrant !== undefined;
  try {
    const origin = gatewayOrigin(gateway);
    if (!/^[a-z0-9-]{1,64}$/.test(app)) throw new Error();
    if (resuming ? !/^rs_[a-f0-9]{64}$/.test(resumeGrant) || !/^[a-f0-9]{32}$/.test(previousSessionID) || grant !== undefined
                 : !/^sg_[a-f0-9]{64}$/.test(grant)) throw new Error();
    const route = `/v1/apps/${app}/webrtc-sessions`;
    const admission = resuming ? `${route}/${previousSessionID}/resume` : route;
    failure = "WebRTC admission request failed";
    const response = await fetch(new URL(admission, origin), {
      method: "POST", headers: {Authorization: `Bearer ${resuming ? resumeGrant : grant}`},
      credentials: "omit", redirect: "error", cache: "no-store", signal: handshake,
    });
    if (response.status !== 201) {
      admissionStatus = response.status;
      failure = `WebRTC admission returned HTTP ${response.status}`;
      // A typed refusal names its reason and when to retry. The JSON body is
      // used because a cross-origin page cannot read the Retry-After header.
      if (admissionStatus === 429 || admissionStatus === 503) {
        try {
          const refusal = await response.json();
          if (Number.isInteger(refusal.retry_after_seconds) && refusal.retry_after_seconds > 0 &&
              refusal.retry_after_seconds <= 3600) retryAfterSeconds = refusal.retry_after_seconds;
          if (refusal.code === "overloaded" || /^capacity_[a-z]+$/.test(refusal.code)) refusalCode = refusal.code;
          // A session refused after admission is named, as the usage export lists it.
          if (/^[a-f0-9]{32}$/.test(refusal.session_id)) refusedSessionID = refusal.session_id;
        } catch {}
      }
      throw new Error();
    }
    failure = "invalid WebRTC admission response";
    const result = await response.json();
    const path = `${route}/${result.session_id}/signaling`;
    if (!/^[a-f0-9]{32}$/.test(result.session_id) || result.signaling_url !== path ||
        (resuming && (result.session_id !== previousSessionID || result.resume_grant === undefined)) ||
        (result.resume_grant !== undefined && !/^rs_[a-f0-9]{64}$/.test(result.resume_grant)) ||
        !/^wa_[a-f0-9]{64}$/.test(result.attach_ticket) || !Array.isArray(result.ice_configuration?.iceServers)) {
      throw new Error();
    }
    sessionID = result.session_id;
    onAdmitted(sessionID);
    failure = "WebRTC attachment or media negotiation failed";
    if (handshake.aborted) throw new Error();
    peer = new RTCPeerConnection(result.ice_configuration);
    await configurePeer(peer, handshake);
    if (handshake.aborted) throw new Error();
    const signaling = new URL(path, origin);
    signaling.protocol = origin.protocol === "https:" ? "wss:" : "ws:";
    socket = new WebSocket(signaling, [`sema-attach.${result.attach_ticket}`]);
    socket.addEventListener("close", event => close(signalingOutcome(event)), {signal: lifetime.signal});
    await waitFor(socket, "open", () => socket.readyState === WebSocket.OPEN, handshake);
    onSignalingOpen();
    await negotiate(peer, socket, handshake);
    const peerState = () => {
      if (peer.connectionState === "failed") {
        close({state: "disconnected", reason: "media_failed"});
      } else if (connected && peer.connectionState === "disconnected") {
        report({state: "disconnected", reason: "media_interrupted"});
      } else if (connected && peer.connectionState === "connected") {
        report({state: "ready"});
      }
      return peer.connectionState === "connected";
    };
    await waitFor(peer, "connectionstatechange", peerState, handshake);
    connected = true;
    peer.addEventListener("connectionstatechange", peerState, {signal: lifetime.signal});
    if (previousSessionID && !resuming) report({state: "state_lost", reason: "new_session"});
    report({state: "ready"});
    return {sessionID, resumeGrant: result.resume_grant, peer, signaling: socket, close: () => close()};
  } catch {
    if (admissionStatus === 410 || (resuming && sessionID)) {
      sessionID ??= previousSessionID;
      close({state: "state_lost", reason: "resident_state_lost"});
    } else {
      close({state: "disconnected", reason: "connection_failed"});
    }
    const error = new Error(handshake.aborted && handshake.reason?.name === "TimeoutError" ? "WebRTC handshake timed out" : failure);
    if (admissionStatus) error.admissionStatus = admissionStatus;
    if (retryAfterSeconds) error.retryAfterSeconds = retryAfterSeconds;
    if (refusalCode) error.refusalCode = refusalCode;
    if (refusedSessionID) error.refusedSessionID = refusedSessionID;
    throw error;
  }
}
