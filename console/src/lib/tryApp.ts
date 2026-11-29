// Trying a deployed app from the console (Plan 26 J5). A run mints a 5-minute session key for
// one app through the organization API, uses it once to mint a one-use session grant, opens one
// session through the gateway, and revokes the key. The key and grant live only in memory.

export type TryTransport = "websocket" | "http_stream" | "webrtc";

export interface TryTimings {
  /** Minting the short-lived key and the one-use grant. */
  readonly grantMs: number;
  /** From the session request to the app's first output. */
  readonly firstOutputMs: number | null;
  /** From the session request to the end of the reply (or media connected, for WebRTC). */
  readonly totalMs: number;
}

export interface TryResult extends TryTimings {
  readonly output: string;
  readonly truncated: boolean;
}

/** Most reply text kept for display; the rest is counted, not shown. */
export const MAX_OUTPUT_CHARS = 16_384;
/** How long a WebSocket run waits for more messages after the first. */
export const WEBSOCKET_QUIET_MS = 750;
export const RUN_TIMEOUT_MS = 30_000;

const APP_NAME = /^[a-z0-9-]{1,64}$/;
const GRANT = /^sg_[a-f0-9]{64}$/;

/**
 * The gateway origin: VITE_SEMA_GATEWAY_URL when set (local development), else the console's own
 * origin, where hosted Semaphore serves the session routes.
 */
export function gatewayOrigin(configured: string | undefined, pageOrigin: string): URL {
  const raw = configured !== undefined && configured.trim() !== "" ? configured.trim() : pageOrigin;
  const url = new URL(raw);
  const loopback = /^(127\.\d+\.\d+\.\d+|\[::1\]|localhost)$/.test(url.hostname);
  if ((url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) || url.username !== "" || url.password !== "") {
    throw new Error("The gateway must be an HTTPS origin, or HTTP on this machine.");
  }
  return new URL(url.origin + "/");
}

export function checkApp(app: string): string {
  if (!APP_NAME.test(app)) throw new Error("Invalid app name.");
  return app;
}

export function checkGrant(grant: string): string {
  if (!GRANT.test(grant)) throw new Error("The API returned an invalid session grant.");
  return grant;
}

export function sessionSocketURL(gateway: URL, app: string): URL {
  const url = new URL(`/v1/apps/${checkApp(app)}/sessions`, gateway);
  url.protocol = gateway.protocol === "https:" ? "wss:" : "ws:";
  return url;
}

/** The app's own HTTP path under the gateway's app route; it must start with a slash. */
export function streamURL(gateway: URL, app: string, path: string): URL {
  const clean = path.trim() === "" ? "/" : path.trim();
  if (!clean.startsWith("/") || clean.startsWith("//") || clean.includes("#")) throw new Error("The path must start with a single /.");
  return new URL(`/v1/apps/${checkApp(app)}${clean}`, gateway);
}

/** Collects reply text up to MAX_OUTPUT_CHARS. */
export class OutputBuffer {
  private text = "";
  private dropped = false;

  add(chunk: string): void {
    const room = MAX_OUTPUT_CHARS - this.text.length;
    if (chunk.length > room) {
      this.text += chunk.slice(0, Math.max(0, room));
      this.dropped = true;
      return;
    }
    this.text += chunk;
  }

  get value(): string {
    return this.text;
  }

  get truncated(): boolean {
    return this.dropped;
  }
}

export interface Clock {
  now(): number;
}

const realClock: Clock = { now: () => performance.now() };

/**
 * Sends one POST with the grant and reads the streamed reply. A non-2xx answer is an error with
 * the gateway's status.
 */
export async function runHttpStream(
  fetcher: typeof fetch,
  url: URL,
  grant: string,
  body: string,
  signal: AbortSignal,
  clock: Clock = realClock,
): Promise<Omit<TryResult, "grantMs">> {
  const started = clock.now();
  const response = await fetcher(url, {
    method: "POST",
    headers: { Authorization: `Bearer ${checkGrant(grant)}`, "Content-Type": "application/json" },
    body,
    credentials: "omit",
    redirect: "error",
    cache: "no-store",
    signal,
  });
  if (!response.ok || response.body === null) {
    throw new Error(`The gateway answered HTTP ${response.status}.`);
  }
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  const output = new OutputBuffer();
  let first: number | null = null;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    if (first === null && value.byteLength > 0) first = clock.now() - started;
    output.add(decoder.decode(value, { stream: true }));
  }
  output.add(decoder.decode());
  return { firstOutputMs: first, totalMs: clock.now() - started, output: output.value, truncated: output.truncated };
}

/** The smallest WebSocket surface a run uses, so tests can supply a fake. */
export interface SocketLike {
  readyState: number;
  send(data: string): void;
  close(code?: number, reason?: string): void;
  addEventListener(type: "open" | "message" | "close" | "error", listener: (event: { data?: unknown; code?: number; reason?: string }) => void): void;
}

export type SocketFactory = (url: URL, protocols: string[]) => SocketLike;

/**
 * Opens one WebSocket session with the grant as the reserved subprotocol (browsers cannot set
 * headers), sends message once, and reads replies until the app is quiet for WEBSOCKET_QUIET_MS
 * after its first message, the socket closes, or the signal aborts.
 */
export function runWebSocket(
  open: SocketFactory,
  url: URL,
  grant: string,
  message: string,
  signal: AbortSignal,
  clock: Clock = realClock,
  quietMs = WEBSOCKET_QUIET_MS,
): Promise<Omit<TryResult, "grantMs">> {
  return new Promise((resolve, reject) => {
    const started = clock.now();
    const output = new OutputBuffer();
    let first: number | null = null;
    let last = started;
    let quiet: ReturnType<typeof setTimeout> | undefined;
    let settled = false;
    const socket = open(url, [`sema-grant.${checkGrant(grant)}`]);
    const finish = (error?: Error) => {
      if (settled) return;
      settled = true;
      if (quiet !== undefined) clearTimeout(quiet);
      signal.removeEventListener("abort", aborted);
      if (socket.readyState <= 1) socket.close(1000, "done");
      if (error !== undefined && first === null) {
        reject(error);
        return;
      }
      resolve({ firstOutputMs: first, totalMs: last - started, output: output.value, truncated: output.truncated });
    };
    const aborted = () => finish(new Error("The run was stopped or timed out."));
    signal.addEventListener("abort", aborted);
    socket.addEventListener("open", () => socket.send(message));
    socket.addEventListener("message", (event) => {
      const now = clock.now();
      if (first === null) first = now - started;
      last = now;
      output.add(typeof event.data === "string" ? event.data : "[binary message]");
      output.add("\n");
      if (quiet !== undefined) clearTimeout(quiet);
      quiet = setTimeout(() => finish(), quietMs);
    });
    socket.addEventListener("close", (event) => {
      last = first === null ? clock.now() : last;
      finish(first === null ? new Error(`The session closed before any output${event.reason ? ` (${event.reason})` : ""}.`) : undefined);
    });
    socket.addEventListener("error", () => finish(new Error("The WebSocket session could not be opened.")));
  });
}

/** The WebRTC admission answer this page relies on (see apps/clients/webrtc/session.mjs). */
export interface WebRTCAdmission {
  readonly sessionId: string;
  readonly signalingURL: URL;
  readonly attachTicket: string;
  readonly iceServers: RTCIceServer[];
}

export function parseWebRTCAdmission(gateway: URL, app: string, value: unknown): WebRTCAdmission {
  const v = value as { session_id?: unknown; signaling_url?: unknown; attach_ticket?: unknown; ice_configuration?: { iceServers?: unknown } };
  const route = `/v1/apps/${checkApp(app)}/webrtc-sessions`;
  if (
    typeof v !== "object" ||
    v === null ||
    typeof v.session_id !== "string" ||
    !/^[a-f0-9]{32}$/.test(v.session_id) ||
    v.signaling_url !== `${route}/${v.session_id}/signaling` ||
    typeof v.attach_ticket !== "string" ||
    !/^wa_[a-f0-9]{64}$/.test(v.attach_ticket) ||
    !Array.isArray(v.ice_configuration?.iceServers)
  ) {
    throw new Error("The gateway returned an invalid WebRTC admission.");
  }
  const signaling = new URL(v.signaling_url, gateway);
  signaling.protocol = gateway.protocol === "https:" ? "wss:" : "ws:";
  return { sessionId: v.session_id, signalingURL: signaling, attachTicket: v.attach_ticket, iceServers: v.ice_configuration.iceServers as RTCIceServer[] };
}

export interface WebRTCCall {
  readonly timings: Omit<TryTimings, "grantMs">;
  readonly remote: MediaStream;
  readonly end: () => void;
}

/**
 * Starts one WebRTC call with the offer/answer convention of Semaphore's reference apps: one
 * JSON SDP offer with gathered ICE candidates over the signaling socket, one JSON answer back.
 * Apps with their own signaling protocol need their own client.
 */
export async function startWebRTC(gateway: URL, app: string, grant: string, local: MediaStream | null, signal: AbortSignal): Promise<WebRTCCall> {
  const started = performance.now();
  const response = await fetch(new URL(`/v1/apps/${checkApp(app)}/webrtc-sessions`, gateway), {
    method: "POST",
    headers: { Authorization: `Bearer ${checkGrant(grant)}` },
    credentials: "omit",
    redirect: "error",
    cache: "no-store",
    signal,
  });
  if (response.status !== 201) throw new Error(`WebRTC admission returned HTTP ${response.status}.`);
  const admission = parseWebRTCAdmission(gateway, app, await response.json());
  const peer = new RTCPeerConnection({ iceServers: admission.iceServers });
  const remote = new MediaStream();
  let firstOutput: number | null = null;
  const firstTrack = new Promise<void>((resolve) => {
    peer.addEventListener("track", (event) => {
      remote.addTrack(event.track);
      if (firstOutput === null) firstOutput = performance.now() - started;
      resolve();
    });
  });
  if (local !== null) {
    for (const track of local.getTracks()) peer.addTrack(track, local);
  } else {
    peer.addTransceiver("audio", { direction: "recvonly" });
    peer.addTransceiver("video", { direction: "recvonly" });
  }
  const socket = new WebSocket(admission.signalingURL, [`sema-attach.${admission.attachTicket}`]);
  const end = () => {
    socket.close(1000, "done");
    peer.close();
  };
  signal.addEventListener("abort", end, { once: true });
  try {
    await new Promise<void>((resolve, reject) => {
      socket.addEventListener("open", () => resolve(), { once: true });
      socket.addEventListener("close", () => reject(new Error("The signaling connection closed.")), { once: true });
    });
    await peer.setLocalDescription(await peer.createOffer());
    if (peer.iceGatheringState !== "complete") {
      await new Promise<void>((resolve) => {
        peer.addEventListener("icegatheringstatechange", () => {
          if (peer.iceGatheringState === "complete") resolve();
        });
      });
    }
    const answer = new Promise<RTCSessionDescriptionInit>((resolve, reject) => {
      socket.addEventListener(
        "message",
        (event) => {
          try {
            const parsed = JSON.parse(String(event.data)) as { type?: unknown; sdp?: unknown };
            if (parsed.type !== "answer" || typeof parsed.sdp !== "string") throw new Error();
            resolve({ type: "answer", sdp: parsed.sdp });
          } catch {
            reject(new Error("The app did not answer with an SDP answer."));
          }
        },
        { once: true },
      );
    });
    socket.send(JSON.stringify(peer.localDescription?.toJSON()));
    await peer.setRemoteDescription(await answer);
    await new Promise<void>((resolve, reject) => {
      const check = () => {
        if (peer.connectionState === "connected") resolve();
        if (peer.connectionState === "failed") reject(new Error("Media could not connect."));
      };
      peer.addEventListener("connectionstatechange", check);
      check();
    });
    await firstTrack;
    return { timings: { firstOutputMs: firstOutput, totalMs: performance.now() - started }, remote, end };
  } catch (error) {
    end();
    throw error;
  }
}
