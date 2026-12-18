// The playground's connection to /v1/realtime (ADR-151 §2, §10): WebRTC through
// /v1/realtime/calls first, WebSocket as the fallback. Both carry the one-use playground secret,
// never an API key. Audio over WebSocket is pcm16 at 24 kHz; over WebRTC it rides the media track.

export const SAMPLE_RATE = 24_000;
const GRANT = /^sg_[a-f0-9]{64}$/;

/** A refusal in OpenAI's error shape: {"error": {"code", "message"}} with Retry-After. */
export class RealtimeRefusal extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly retryAfterS: number | null,
  ) {
    super(message);
    this.name = "RealtimeRefusal";
  }
}

const CODE = /^[a-z][a-z_]{0,62}[a-z]$/;

/** Reads a refusal body and headers; an unreadable one still keeps its status. */
export function parseRefusal(status: number, body: unknown, retryAfter: string | null): RealtimeRefusal {
  const err = typeof body === "object" && body !== null && "error" in body ? (body as { error: unknown }).error : null;
  const rec = typeof err === "object" && err !== null ? (err as Record<string, unknown>) : {};
  const code = typeof rec.code === "string" && CODE.test(rec.code) ? rec.code : status === 402 ? "insufficient_credit" : status === 429 ? "rate_limited" : `http_${status}`;
  const message = typeof rec.message === "string" ? rec.message.slice(0, 300) : "";
  const seconds = retryAfter !== null && /^\d{1,6}$/.test(retryAfter.trim()) ? Number(retryAfter.trim()) : null;
  return new RealtimeRefusal(status, code, message, seconds);
}

export function realtimeURL(gateway: URL, model: string, kind: "calls" | "socket"): URL {
  const url = new URL(kind === "calls" ? "/v1/realtime/calls" : "/v1/realtime", gateway);
  url.searchParams.set("model", model);
  if (kind === "socket") url.protocol = gateway.protocol === "https:" ? "wss:" : "ws:";
  return url;
}

export interface Handlers {
  readonly onEvent: (event: unknown) => void;
  readonly onClose: (code: number | null, reason: string) => void;
}

export interface Connection {
  readonly transport: "webrtc" | "websocket";
  send(event: Record<string, unknown>): void;
  /** Pauses or resumes sending microphone audio (mute and push-to-talk). */
  setMicLive(live: boolean): void;
  rttMs(): Promise<number | null>;
  /** Mixed microphone and model audio, for the browser-only recording. */
  readonly recordStream: MediaStream | null;
  close(): void;
}

function checkSecret(secret: string): string {
  if (!GRANT.test(secret)) throw new Error("The playground secret has an unexpected shape.");
  return secret;
}

/** Mixes the mic and the model's audio into one stream that MediaRecorder can record. */
function mixer(ctx: AudioContext, mic: MediaStream): { dest: MediaStreamAudioDestinationNode; addRemote: (s: MediaStream) => void } {
  const dest = ctx.createMediaStreamDestination();
  ctx.createMediaStreamSource(mic).connect(dest);
  return { dest, addRemote: (s) => ctx.createMediaStreamSource(s).connect(dest) };
}

export async function connectWebRTC(gateway: URL, model: string, secret: string, mic: MediaStream, handlers: Handlers): Promise<Connection> {
  checkSecret(secret);
  const pc = new RTCPeerConnection();
  const ctx = new AudioContext();
  const mix = mixer(ctx, mic);
  const audio = new Audio();
  audio.autoplay = true;
  const channel = pc.createDataChannel("oai-events");
  let closed = false;
  const teardown = () => {
    channel.close();
    pc.close();
    void ctx.close();
    audio.srcObject = null;
  };
  // Any end, the server's or ours, releases the peer connection, the audio context and the
  // player before telling the session.
  const finish = (code: number | null, reason: string) => {
    if (closed) return;
    closed = true;
    teardown();
    handlers.onClose(code, reason);
  };
  pc.ontrack = (e) => {
    const stream = e.streams[0];
    if (stream === undefined) return;
    audio.srcObject = stream;
    mix.addRemote(stream);
  };
  for (const track of mic.getAudioTracks()) pc.addTrack(track, mic);
  channel.onmessage = (e) => {
    try {
      handlers.onEvent(JSON.parse(String(e.data)));
    } catch {
      handlers.onEvent(String(e.data));
    }
  };
  channel.onclose = () => finish(null, "");
  pc.onconnectionstatechange = () => {
    if (pc.connectionState === "failed") finish(null, "client_disconnected");
  };
  try {
    await pc.setLocalDescription(await pc.createOffer());
    const response = await fetch(realtimeURL(gateway, model, "calls"), {
      method: "POST",
      headers: { Authorization: `Bearer ${secret}`, "Content-Type": "application/sdp" },
      body: pc.localDescription?.sdp ?? "",
      credentials: "omit",
      signal: AbortSignal.timeout(CONNECT_TIMEOUT_MS),
    });
    if (!response.ok) {
      let body: unknown = null;
      try {
        body = await response.json();
      } catch {
        body = null;
      }
      throw parseRefusal(response.status, body, response.headers.get("Retry-After"));
    }
    await pc.setRemoteDescription({ type: "answer", sdp: await response.text() });
  } catch (error) {
    closed = true;
    teardown();
    throw error;
  }
  return {
    transport: "webrtc",
    send: (event) => {
      if (channel.readyState === "open") channel.send(JSON.stringify(event));
    },
    setMicLive: (live) => mic.getAudioTracks().forEach((t) => (t.enabled = live)),
    rttMs: async () => {
      const stats = await pc.getStats();
      let rtt: number | null = null;
      stats.forEach((s: { type?: string; state?: string; nominated?: boolean; currentRoundTripTime?: number }) => {
        if (s.type === "candidate-pair" && s.state === "succeeded" && s.nominated && typeof s.currentRoundTripTime === "number") rtt = s.currentRoundTripTime * 1000;
      });
      return rtt;
    },
    recordStream: mix.dest.stream,
    close: () => finish(1000, "closed"),
  };
}

function toBase64(pcm: Int16Array): string {
  const bytes = new Uint8Array(pcm.buffer, pcm.byteOffset, pcm.byteLength);
  let text = "";
  for (let i = 0; i < bytes.length; i += 0x8000) text += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(text);
}

/** How long the SDP exchange or the WebSocket handshake may take before the attempt fails. */
export const CONNECT_TIMEOUT_MS = 15_000;

/** Linear resampling of mono float samples, for the WebSocket's 24 kHz pcm16 input. */
export function resample(input: Float32Array, fromRate: number, toRate: number): Float32Array {
  if (fromRate === toRate || input.length === 0) return input;
  const length = Math.max(1, Math.round((input.length * toRate) / fromRate));
  const out = new Float32Array(length);
  const step = fromRate / toRate;
  for (let i = 0; i < length; i += 1) {
    const at = i * step;
    const lo = Math.floor(at);
    const hi = Math.min(lo + 1, input.length - 1);
    const a = input[lo] ?? 0;
    out[i] = a + ((input[hi] ?? 0) - a) * (at - lo);
  }
  return out;
}

/** Float samples to little-endian pcm16. */
export function floatToPcm16(samples: Float32Array): Int16Array {
  const out = new Int16Array(samples.length);
  for (let i = 0; i < samples.length; i += 1) {
    const v = Math.max(-1, Math.min(1, samples[i] ?? 0));
    out[i] = v < 0 ? v * 0x8000 : v * 0x7fff;
  }
  return out;
}

/** base64 pcm16 to float samples. */
export function pcm16ToFloat(base64: string): Float32Array<ArrayBuffer> {
  const raw = atob(base64);
  const usable = raw.length - (raw.length % 2);
  const out = new Float32Array(usable / 2);
  for (let i = 0; i < out.length; i += 1) {
    const lo = raw.charCodeAt(i * 2);
    const hi = raw.charCodeAt(i * 2 + 1);
    const v = (hi << 8) | lo;
    out[i] = (v >= 0x8000 ? v - 0x10000 : v) / 0x8000;
  }
  return out;
}

export async function connectWebSocket(gateway: URL, model: string, secret: string, mic: MediaStream, handlers: Handlers): Promise<Connection> {
  checkSecret(secret);
  const socket = new WebSocket(realtimeURL(gateway, model, "socket"), ["realtime", `openai-insecure-api-key.${secret}`]);
  // The context runs at the device rate (Firefox refuses to connect a mic to a context at another
  // rate); input is resampled to 24 kHz before it is sent, and output buffers are 24 kHz.
  const ctx = new AudioContext();
  const mix = mixer(ctx, mic);
  const out = ctx.createGain();
  out.connect(ctx.destination);
  out.connect(mix.dest);
  let playAt = 0;
  let micLive = true;
  const source = ctx.createMediaStreamSource(mic);
  // ScriptProcessor needs no separate worklet file; 4096 frames is ~170 ms at 24 kHz.
  const proc = ctx.createScriptProcessor(4096, 1, 1);
  proc.onaudioprocess = (e) => {
    if (!micLive || socket.readyState !== WebSocket.OPEN) return;
    socket.send(JSON.stringify({ type: "input_audio_buffer.append", audio: toBase64(floatToPcm16(resample(e.inputBuffer.getChannelData(0), ctx.sampleRate, SAMPLE_RATE))) }));
  };
  source.connect(proc);
  proc.connect(ctx.destination);
  const play = (delta: string) => {
    const samples = pcm16ToFloat(delta);
    if (samples.length === 0) return;
    const buffer = ctx.createBuffer(1, samples.length, SAMPLE_RATE);
    buffer.copyToChannel(samples, 0);
    const node = ctx.createBufferSource();
    node.buffer = buffer;
    node.connect(out);
    playAt = Math.max(playAt, ctx.currentTime + 0.02);
    node.start(playAt);
    playAt += buffer.duration;
  };
  const stopPlayback = () => {
    playAt = 0;
    out.disconnect();
    out.connect(ctx.destination);
    out.connect(mix.dest);
  };
  const teardown = () => {
    proc.disconnect();
    source.disconnect();
    void ctx.close();
  };
  await new Promise<void>((resolve, reject) => {
    const timer = setTimeout(() => socket.close(), CONNECT_TIMEOUT_MS);
    socket.onopen = () => (clearTimeout(timer), resolve());
    socket.onerror = () => undefined;
    socket.onclose = (e) => {
      clearTimeout(timer);
      teardown();
      // A browser can't read an HTTP refusal before the upgrade, so it arrives as a bare close.
      reject(new RealtimeRefusal(0, "websocket_refused", e.reason || "The gateway refused the WebSocket. Browsers cannot read why; the WebRTC path reports the code.", null));
    };
  });
  socket.onmessage = (e) => {
    let event: unknown;
    try {
      event = JSON.parse(String(e.data));
    } catch {
      event = String(e.data);
    }
    if (typeof event === "object" && event !== null) {
      const typed = event as { type?: unknown; delta?: unknown };
      if (typed.type === "response.output_audio.delta" && typeof typed.delta === "string") play(typed.delta);
      if (typed.type === "input_audio_buffer.speech_started") stopPlayback();
    }
    handlers.onEvent(event);
  };
  socket.onclose = (e) => {
    teardown();
    handlers.onClose(e.code, e.reason);
  };
  return {
    transport: "websocket",
    send: (event) => {
      if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(event));
    },
    setMicLive: (live) => {
      micLive = live;
    },
    rttMs: async () => null,
    recordStream: mix.dest.stream,
    close: () => socket.close(1000, "closed"),
  };
}
