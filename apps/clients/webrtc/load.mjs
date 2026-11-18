import {connectWebRTC} from "./session.mjs";
import {negotiateFixture, prepareFixtureOffer} from "./fixture.mjs";

const post = (path, data) => fetch(path, {
  method: "POST",
  cache: "no-store",
  credentials: "omit",
  headers: {"Content-Type": "application/json"},
  body: data === undefined ? undefined : JSON.stringify(data),
});

const milliseconds = () => performance.now();
const stamp = value => new Date(performance.timeOrigin + value).toISOString();

async function attempt(job) {
  const r = {id: job.id, sent: 0, received: 0,
    decoded_color_changes: 0, max_gap_ms: 0, healthy_seconds: 0, missed_send_ticks: 0,
    send_lateness: Array(1001).fill(0)};
  const stop = new AbortController();
  const video = document.createElement("video");
  video.autoplay = true;
  video.muted = true;
  video.playsInline = true;
  // Keep a rendered element so Chromium schedules decoded-frame callbacks.
  video.width = video.height = 16;
  document.body.appendChild(video);
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = 8;
  const pixels = canvas.getContext("2d", {willReadFrequently: true});
  const start = milliseconds();
  r.requested_at = stamp(start);
  let admission, firstInput, firstFrame, lastFrame, channel, frameRequest, result;
  let serviceDeadline = Infinity;
  let lastColor = "", disconnected, stopped = false;
  const observedColors = new Set();
  const connectionLost = new AbortController();

  function observeGap(gap) {
    r.max_gap_ms = Math.max(r.max_gap_ms, gap);
    if (!job.max_gap_ms || gap <= job.max_gap_ms) r.healthy_seconds += gap / 1000;
  }
  function frame(time) {
    if (stopped || time > serviceDeadline) return;
    frameRequest = video.requestVideoFrameCallback(frame);
    if (firstInput === undefined) return;
    pixels.drawImage(video, 0, 0, 8, 8);
    const [red, green, blue] = pixels.getImageData(4, 4, 1, 1).data;
    let color = "";
    if (red > 150 && green < 80 && blue < 80) color = "red";
    if (blue > 150 && red < 80 && green < 80) color = "blue";
    if (!color) return;
    observedColors.add(color);
    if (firstFrame === undefined) {
      firstFrame = time;
      r.first_media_at = stamp(time);
      r.first_useful_ms = Math.max(0, time - firstInput);
      r.first_media_ms = Math.max(0, time - admission);
    } else {
      observeGap(time - lastFrame);
      if (lastColor !== color) r.decoded_color_changes++;
    }
    lastFrame = time;
    lastColor = color;
    r.received++;
  }

  try {
    result = await connectWebRTC({gateway: job.gateway, app: job.app, grant: job.grant, previousSessionID: job.previous,
      signal: stop.signal, handshakeMs: job.handshake_ms,
      onAdmitted(id) {
        admission = milliseconds();
        r.session_id = id;
        r.admitted_at = stamp(admission);
        r.queue_wait_ms = admission - start;
        void post("/admitted", {id: job.id, session_id: id, admitted_at: r.admitted_at,
          requested_at: r.requested_at, queue_wait_ms: r.queue_wait_ms}).catch(() => {});
        if (job.behavior === 1) stop.abort();
      },
      onSignalingOpen() { r.upgraded_at = stamp(milliseconds()); },
      onState(outcome) {
        if (r.peer_ready_at && (outcome.state === "state_lost" || outcome.state === "disconnected") &&
            outcome.reason !== "media_interrupted" && !stopped) {
          disconnected = outcome.reason;
          connectionLost.abort();
        }
      },
      async configurePeer(peer, signal) {
        peer.addTransceiver("video", {direction: "recvonly"});
        channel = peer.createDataChannel("control");
        peer.ontrack = event => {
          video.srcObject = event.streams[0] || new MediaStream([event.track]);
          frameRequest = video.requestVideoFrameCallback(frame);
        };
        await prepareFixtureOffer(peer, signal);
        if (job.attach_delay_ms) await waitForTime(admission + job.attach_delay_ms, signal);
      },
      negotiate: (peer, signaling, signal) => negotiateFixture(peer, signaling, signal, () => {
        firstInput = milliseconds();
        r.first_input_at = stamp(firstInput);
      }),
    });
    const ready = milliseconds();
    r.peer_ready_at = stamp(ready);
    const deadline = ready + job.duration_ms;
    serviceDeadline = deadline;
    const step = job.cadence_ms;
    const send = () => {
      if (channel.readyState !== "open") return false;
      channel.send(job.controls[r.sent % job.controls.length]);
      r.sent++;
      return true;
    };
    let next = ready + step;
    while (!disconnected && next < deadline) {
      await waitForTime(next, connectionLost.signal);
      if (disconnected) break;
      const now = milliseconds();
      const lastDue = Math.min(now, deadline);
      const stale = Math.min(lastDue - step, now - 1000);
      if (next <= stale) {
        const count = Math.floor((stale - next) / step) + 1;
        r.send_lateness[1000] += count;
        r.missed_send_ticks += count;
        next += count * step;
      }
      while (next <= lastDue && next < deadline) {
        const skipped = next + step <= lastDue || now >= deadline || !send();
        if (skipped) r.missed_send_ticks++;
        r.send_lateness[Math.min(1000, Math.max(0, Math.ceil(now - next)))]++;
        next += step;
      }
    }
    await waitForTime(deadline, connectionLost.signal);
    const serviceEnd = Math.min(milliseconds(), deadline);
    r.service_ended_at = stamp(serviceEnd);
    r.decoded_colors = [...observedColors];
    if (r.received > 1) {
      r.timing = {presented_frame_interval_mean_ms: (lastFrame - firstFrame) / (r.received - 1)};
    }
    try {
      const stats = await result.peer.getStats();
      for (const transport of stats.values()) {
        if (transport.type !== "transport" || !transport.selectedCandidatePairId) continue;
        const pair = stats.get(transport.selectedCandidatePairId);
        const local = stats.get(pair?.localCandidateId);
        if (local) {
          r.ice_local_candidate_type = local.candidateType;
          r.ice_relay_protocol = local.relayProtocol;
          if (pair.responsesReceived > 0 && Number.isFinite(pair.currentRoundTripTime) && pair.currentRoundTripTime >= 0) {
            (r.timing ??= {}).ice_pair_rtt_ms = pair.currentRoundTripTime * 1000;
          }
          break;
        }
      }
    } catch {
      // If the peer closed, absence of a candidate observation is reported as such.
    }
    if (lastFrame !== undefined) observeGap(Math.max(0, serviceEnd - lastFrame));
    if (disconnected) {
      r.outcome = "disconnected";
      r.reason = disconnected;
    } else if (firstFrame === undefined) {
      r.outcome = "no_media";
      r.reason = "no decoded fixture frame";
    } else if (job.max_gap_ms && r.max_gap_ms > job.max_gap_ms) {
      r.outcome = "media_stall";
      r.reason = "decoded frame gap exceeded max_gap_ms";
    } else if (job.behavior === 2) {
      r.outcome = "planned_drop";
      r.reason = "client stopped signaling and media before fresh reconnect";
      r.planned_seconds = job.duration_ms / 1000;
    } else {
      r.outcome = "ok";
    }
  } catch (error) {
    if (job.behavior === 1 && r.session_id) {
      r.outcome = "planned_abandon";
      r.reason = "client stopped after admission before attaching signaling";
      r.expect_unconnected = true;
    } else if (error.admissionStatus === 429 || error.admissionStatus === 502 || error.admissionStatus === 503) {
      // A 502 or 503 without a session ID or capacity code is retried with a fresh grant
      // (ADR-095); the driver reads the status here.
      r.outcome = "refused";
      r.admission_status = error.admissionStatus;
      r.reason = `HTTP ${error.admissionStatus}` + (error.refusalCode ? ` ${error.refusalCode}` : "");
      if (error.retryAfterSeconds) r.retry_after_ms = error.retryAfterSeconds * 1000;
      // Admitted, then refused: the usage export lists it as unconnected under this ID.
      if (error.refusedSessionID) {
        r.session_id = error.refusedSessionID;
        r.expect_unconnected = true;
      }
    } else {
      r.outcome = "connect_error";
      r.reason = "browser admission, signaling or media probe failed";
    }
  } finally {
    stopped = true;
    if (frameRequest !== undefined) video.cancelVideoFrameCallback(frameRequest);
    result?.close();
    video.remove();
  }
  r.ended_at = stamp(milliseconds());
  return r;
}

function waitForTime(at, signal) {
  if (signal.aborted) return Promise.resolve();
  return new Promise(resolve => {
    const finish = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", finish);
      resolve();
    };
    const timer = setTimeout(finish, Math.max(0, at - milliseconds()));
    signal.addEventListener("abort", finish, {once: true});
  });
}

async function run() {
  while (true) {
    const response = await post("/next");
    if (!response.ok) return;
    const job = await response.json();
    // The Go scheduler bounds outstanding work. Keep polling while peers are active.
    void attempt(job).then(result => post("/result", result)).catch(() => {});
  }
}
void run().catch(() => {});
