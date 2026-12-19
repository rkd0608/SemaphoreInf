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

// Glass-to-glass stamp (semafore_media::video::stamp): 40 square cells across the top of the
// frame, each width/40 pixels: white, black (sync), 32 bits of the source's Unix ms clock modulo
// 2^32, then 6 bits of a frame counter, most significant bit first, white = 1.
const STAMP_CELLS = 40;
export function readStamp(rgba, width) {
  const cell = Math.max(4, Math.floor(width / STAMP_CELLS));
  if (width < STAMP_CELLS * 4) return undefined;
  const sample = index => {
    const cx = index * cell + Math.floor(cell / 2), cy = Math.floor(cell / 2);
    let sum = 0;
    for (let dy = -1; dy <= 1; dy++) {
      for (let dx = -1; dx <= 1; dx++) {
        const i = ((cy + dy) * width + cx + dx) * 4;
        sum += 0.299 * rgba[i] + 0.587 * rgba[i + 1] + 0.114 * rgba[i + 2];
      }
    }
    return sum / 9;
  };
  const white = sample(0), black = sample(1);
  if (white < black + 64) return undefined;
  const threshold = (white + black) / 2;
  let clock = 0, counter = 0;
  for (let index = 2; index < 34; index++) clock = clock * 2 + (sample(index) > threshold ? 1 : 0);
  for (let index = 34; index < STAMP_CELLS; index++) counter = counter * 2 + (sample(index) > threshold ? 1 : 0);
  return {clock, counter};
}

// Signed milliseconds from a stamp's clock to a Unix ms time, modulo 2^32.
export function stampDelay(clock, unixMs) {
  const wrap = 2 ** 32;
  let delay = ((Math.floor(unixMs) % wrap) - clock + wrap) % wrap;
  if (delay >= wrap / 2) delay -= wrap;
  return delay;
}

function percentile(sorted, p) {
  return sorted[Math.min(sorted.length - 1, Math.round((sorted.length - 1) * p))];
}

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
  const glass = {delays: [], last: undefined, gaps: 0};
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
  // A decoded frame's stamp: its delay from generation to expected display, and counter gaps.
  function glassColor(metadata) {
    const width = metadata.width || video.videoWidth;
    const cell = Math.max(4, Math.floor(width / STAMP_CELLS));
    if (canvas.width !== width || canvas.height !== cell) {
      canvas.width = width;
      canvas.height = cell;
    }
    pixels.drawImage(video, 0, 0, width, cell, 0, 0, width, cell);
    const read = readStamp(pixels.getImageData(0, 0, width, cell).data, width);
    if (!read) return "";
    const shown = performance.timeOrigin + (metadata.expectedDisplayTime ?? milliseconds());
    glass.delays.push(stampDelay(read.clock, shown));
    if (glass.last !== undefined) {
      const step = (read.counter - glass.last + 64) % 64;
      if (step > 1 && step < 32) glass.gaps += step - 1;
    }
    glass.last = read.counter;
    return "stamp";
  }
  function frame(time, metadata) {
    if (stopped || time > serviceDeadline) return;
    frameRequest = video.requestVideoFrameCallback(frame);
    if (firstInput === undefined) return;
    let color = "";
    if (job.glass) {
      color = glassColor(metadata);
    } else {
      pixels.drawImage(video, 0, 0, 8, 8);
      const [red, green, blue] = pixels.getImageData(4, 4, 1, 1).data;
      if (red > 150 && green < 80 && blue < 80) color = "red";
      if (blue > 150 && red < 80 && green < 80) color = "blue";
    }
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
        // A Semafore runtime needs runtime.hello first on the control channel.
        if (job.setup?.length) {
          channel.addEventListener("open", () => job.setup.forEach(text => channel.send(text)), {once: true});
        }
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
      if (channel.readyState !== "open" || !job.controls.length) return false;
      channel.send(job.controls[r.sent % job.controls.length]);
      r.sent++;
      return true;
    };
    let next = ready + step;
    while (!disconnected && next < deadline && job.controls.length) {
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
    if (job.glass && glass.delays.length) {
      const sorted = [...glass.delays].sort((a, b) => a - b);
      Object.assign(r.timing ??= {}, {
        glass_to_glass_p50_ms: percentile(sorted, 0.5), glass_to_glass_p95_ms: percentile(sorted, 0.95),
        glass_to_glass_p99_ms: percentile(sorted, 0.99), glass_to_glass_max_ms: sorted[sorted.length - 1],
        glass_frames: sorted.length, glass_counter_gaps: glass.gaps,
      });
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
      r.reason = job.glass ? "no decoded frame with a readable stamp" : "no decoded fixture frame";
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
