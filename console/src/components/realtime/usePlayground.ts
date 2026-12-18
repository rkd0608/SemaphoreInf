// Drives one playground session: microphone, secret, WebRTC (WebSocket fallback), the free
// waiting states, the browser-only recording and the RTT probe. The session's visible state is
// the pure reducer in lib/realtime/session.ts.
import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import { isDemo } from "../../api/runtime";
import { gatewayOrigin } from "../../lib/tryApp";
import { refusalCopy, waitingPhase } from "../../lib/realtime/reasons";
import { initialSession, isActive, sessionReducer, type SessionState } from "../../lib/realtime/session";
import { connectWebRTC, connectWebSocket, RealtimeRefusal, type Connection, type Handlers } from "../../lib/realtime/transport";

export interface Grant {
  readonly secret: string;
  readonly resolvedModel: string;
  readonly maxSessionSeconds: number;
  readonly idleTimeoutSeconds: number;
}

export interface PlaygroundTarget {
  /** The ref the session connects to: owner/name@date, or an app name. */
  readonly model: string;
  readonly mint: (preset: Record<string, unknown>, signal: AbortSignal) => Promise<Grant>;
  /** Called once, when the first session.created arrives. */
  readonly onLive?: () => void;
}

export interface StartOptions {
  readonly preset: Record<string, unknown>;
  readonly pushToTalk: boolean;
  /** Type instead of talking: no microphone is opened. */
  readonly textOnly: boolean;
}

/** Most waiting retries before the playground gives up and shows the refusal. */
const MAX_WAITS = 40;
const sleep = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const t = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => (clearTimeout(t), resolve()), { once: true });
  });

/** A silent stream for text-only sessions, so WebRTC still has an audio track to negotiate. */
function silentStream(): MediaStream {
  const ctx = new AudioContext();
  const dest = ctx.createMediaStreamDestination();
  const osc = ctx.createOscillator();
  const gain = ctx.createGain();
  gain.gain.value = 0;
  osc.connect(gain).connect(dest);
  osc.start();
  return dest.stream;
}

export interface Playground {
  readonly state: SessionState;
  readonly now: number;
  readonly rttMs: number | null;
  readonly muted: boolean;
  readonly talking: boolean;
  readonly recording: Blob | null;
  start(options: StartOptions): void;
  end(): void;
  reset(): void;
  sendText(text: string): void;
  setMuted(muted: boolean): void;
  pushToTalk(down: boolean): void;
}

export function usePlayground(target: PlaygroundTarget): Playground {
  const [state, dispatch] = useReducer(sessionReducer, initialSession);
  const [now, setNow] = useState(() => Date.now());
  const [rttMs, setRtt] = useState<number | null>(null);
  const [muted, setMutedState] = useState(false);
  const [talking, setTalking] = useState(false);
  const [recording, setRecording] = useState<Blob | null>(null);
  const conn = useRef<Connection | null>(null);
  const abort = useRef<AbortController | null>(null);
  const mic = useRef<MediaStream | null>(null);
  const recorder = useRef<MediaRecorder | null>(null);
  const ptt = useRef(false);
  const liveFired = useRef(false);
  const targetRef = useRef(target);
  targetRef.current = target;

  const active = isActive(state.phase);
  useEffect(() => {
    if (!active) return;
    const t = setInterval(() => setNow(Date.now()), 250);
    return () => clearInterval(t);
  }, [active]);

  useEffect(() => {
    if (state.phase !== "live") return;
    const probe = async () => setRtt((await conn.current?.rttMs()) ?? null);
    void probe();
    const t = setInterval(() => void probe(), 2_000);
    return () => clearInterval(t);
  }, [state.phase]);

  const releaseMic = useCallback(() => {
    mic.current?.getTracks().forEach((t) => t.stop());
    mic.current = null;
    if (recorder.current?.state === "recording") recorder.current.stop();
  }, []);

  useEffect(() => () => {
    abort.current?.abort();
    conn.current?.close();
    releaseMic();
  }, [releaseMic]);

  const handlers = (): Handlers => ({
    onEvent: (event) => {
      dispatch({ type: "server", at: Date.now(), event });
      if (typeof event === "object" && event !== null && (event as { type?: unknown }).type === "session.created") {
        if (!liveFired.current) {
          liveFired.current = true;
          targetRef.current.onLive?.();
        }
        startRecorder();
      }
    },
    onClose: (code, reason) => {
      dispatch({ type: "closed", at: Date.now(), code, reason });
      conn.current = null;
      releaseMic();
    },
  });

  function startRecorder() {
    const stream = conn.current?.recordStream;
    if (!stream || typeof MediaRecorder === "undefined" || recorder.current?.state === "recording") return;
    const chunks: Blob[] = [];
    const r = new MediaRecorder(stream);
    r.ondataavailable = (e) => e.data.size > 0 && chunks.push(e.data);
    r.onstop = () => setRecording(new Blob(chunks, { type: r.mimeType || "audio/webm" }));
    r.start(1_000);
    recorder.current = r;
  }

  async function connect(grant: Grant, stream: MediaStream, preset: Record<string, unknown>): Promise<Connection> {
    const model = targetRef.current.model;
    if (isDemo) {
      const { demoConnection } = await import("../../api/mock/realtimeConnection");
      dispatch({ type: "connecting", at: Date.now(), transport: "webrtc", note: "demo: scripted model" });
      return demoConnection(handlers(), grant.maxSessionSeconds);
    }
    const gateway = gatewayOrigin(import.meta.env.VITE_SEMA_GATEWAY_URL, window.location.origin);
    if (typeof RTCPeerConnection !== "undefined") {
      dispatch({ type: "connecting", at: Date.now(), transport: "webrtc", note: "SDP offer" });
      try {
        return await connectWebRTC(gateway, model, grant.secret, stream, handlers());
      } catch (error) {
        if (error instanceof RealtimeRefusal && error.status !== 404 && error.status !== 0) throw error;
        dispatch({ type: "note", at: Date.now(), text: "WebRTC unavailable; falling back to WebSocket", tone: "warn" });
      }
      // The WebRTC attempt may have spent the one-use secret: mint another for the socket.
      const again = await targetRef.current.mint(preset, abort.current?.signal ?? new AbortController().signal);
      grant = { ...grant, secret: again.secret };
    }
    dispatch({ type: "connecting", at: Date.now(), transport: "websocket", note: "pcm16 24 kHz" });
    return connectWebSocket(gateway, model, grant.secret, stream, handlers());
  }

  const start = useCallback((options: StartOptions) => {
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    liveFired.current = false;
    setRecording(null);
    setRtt(null);
    ptt.current = options.pushToTalk;
    dispatch({ type: "start", at: Date.now() });
    void (async () => {
      let stream: MediaStream;
      try {
        stream = options.textOnly || isDemo ? silentStream() : await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
      } catch (error) {
        dispatch({ type: "mic_blocked", at: Date.now(), error: error instanceof DOMException ? error.name : "the microphone could not be opened" });
        return;
      }
      mic.current = stream;
      for (let attempt = 0; attempt < MAX_WAITS && !controller.signal.aborted; attempt += 1) {
        try {
          const grant = await targetRef.current.mint(options.preset, controller.signal);
          dispatch({ type: "granted", at: Date.now(), resolvedModel: grant.resolvedModel, maxSessionSeconds: grant.maxSessionSeconds, idleTimeoutSeconds: grant.idleTimeoutSeconds });
          const c = await connect(grant, stream, options.preset);
          if (controller.signal.aborted) {
            c.close();
            return;
          }
          conn.current = c;
          if (ptt.current) c.setMicLive(false);
          return;
        } catch (error) {
          if (controller.signal.aborted) return;
          if (error instanceof RealtimeRefusal) {
            const copy = refusalCopy(error.code, error.message);
            if (copy.retry) {
              dispatch({ type: "waiting", at: Date.now(), phase: waitingPhase(error.code), code: error.code, retryAfterS: error.retryAfterS });
              await sleep(Math.min(30, Math.max(2, error.retryAfterS ?? 3)) * 1000, controller.signal);
              continue;
            }
            dispatch({ type: "refused", at: Date.now(), refusal: { code: error.code, message: error.message, status: error.status, retryAfterS: error.retryAfterS } });
          } else {
            dispatch({ type: "refused", at: Date.now(), refusal: { code: "client_error", message: error instanceof Error ? error.message : "The session could not start.", status: 0, retryAfterS: null } });
          }
          releaseMic();
          return;
        }
      }
      if (!controller.signal.aborted) dispatch({ type: "refused", at: Date.now(), refusal: { code: "wait_gave_up", message: "No capacity came free in time. Nothing was charged.", status: 0, retryAfterS: null } });
      releaseMic();
    })();
  }, [releaseMic]);

  const end = useCallback(() => {
    abort.current?.abort();
    const live = conn.current;
    conn.current = null;
    // Ending is the user's word: the session ends here at once, without waiting for the server
    // to confirm the close (a hung gateway must not keep the playground live). A later close
    // event from the transport is ignored by the reducer.
    live?.close();
    dispatch({ type: "closed", at: Date.now(), code: live ? 1000 : null, reason: live ? "closed" : "cancelled" });
    releaseMic();
  }, [releaseMic]);

  const reset = useCallback(() => {
    end();
    dispatch({ type: "reset" });
  }, [end]);

  const sendText = useCallback((text: string) => {
    const c = conn.current;
    if (!c || text.trim() === "") return;
    const item = { type: "conversation.item.create", item: { type: "message", role: "user", content: [{ type: "input_text", text: text.trim() }] } };
    c.send(item);
    c.send({ type: "response.create" });
    dispatch({ type: "client", at: Date.now(), event: item });
    dispatch({ type: "client", at: Date.now(), event: { type: "response.create" } });
  }, []);

  const setMuted = useCallback((value: boolean) => {
    setMutedState(value);
    conn.current?.setMicLive(!value && !ptt.current);
  }, []);

  const pushToTalk = useCallback((down: boolean) => {
    const c = conn.current;
    if (!c || !ptt.current) return;
    setTalking(down);
    c.setMicLive(down);
    if (!down) {
      for (const event of [{ type: "input_audio_buffer.commit" }, { type: "response.create" }]) {
        c.send(event);
        dispatch({ type: "client", at: Date.now(), event });
      }
    }
  }, []);

  return { state, now, rttMs, muted, talking, recording, start, end, reset, sendText, setMuted, pushToTalk };
}
