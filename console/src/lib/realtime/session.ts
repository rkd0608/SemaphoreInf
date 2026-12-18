// The playground session as a pure reducer (Plan 39 §9a, ADR-151 §7-§11): the visible states
// (queued, warming, connecting, live, ended with a typed reason), the transcript built from the
// model's transcript events, per-turn first-audio latency from semafore.latency, and the raw
// event log. The transport code in transport.ts feeds it; React only renders it.

export type Phase = "ready" | "mic_blocked" | "checking" | "queued" | "warming" | "connecting" | "live" | "ended" | "refused";
export type Transport = "webrtc" | "websocket";

export interface Turn {
  readonly id: string;
  readonly role: "user" | "model" | "system";
  readonly text: string;
  readonly firstAudioMs?: number;
  /** The model was interrupted (barge-in or response.cancel). */
  readonly cut?: boolean;
  readonly done: boolean;
  readonly tone?: "warn";
}

export interface LoggedEvent {
  readonly seq: number;
  /** Milliseconds since the session request. */
  readonly t: number;
  readonly dir: "in" | "out" | "local";
  readonly type: string;
  readonly meta: string;
  readonly tone?: "warn" | "bad";
  readonly raw?: unknown;
}

export interface Refusal {
  readonly code: string;
  readonly message: string;
  readonly status: number;
  readonly retryAfterS: number | null;
}

export interface Ended {
  readonly reason: string;
  readonly code: number | null;
}

export interface SessionState {
  readonly phase: Phase;
  readonly transport: Transport | null;
  readonly requestedAt: number | null;
  /** When session.created arrived: the billing clock starts here (ADR-151 §11.1). */
  readonly liveAt: number | null;
  readonly endedAt: number | null;
  readonly maxSessionSeconds: number | null;
  readonly idleTimeoutSeconds: number | null;
  readonly resolvedModel: string | null;
  readonly goingAway: { readonly reason: string; readonly deadline: number } | null;
  readonly creditsLow: { readonly timeLeftMs: number; readonly at: number } | null;
  readonly ended: Ended | null;
  readonly refusal: Refusal | null;
  readonly turns: readonly Turn[];
  readonly latencies: readonly number[];
  readonly events: readonly LoggedEvent[];
  readonly droppedEvents: number;
  readonly retries: number;
  readonly seq: number;
}

/** Most events kept in the log; older ones are counted, not shown. */
export const MAX_EVENTS = 600;

export const initialSession: SessionState = {
  phase: "ready",
  transport: null,
  requestedAt: null,
  liveAt: null,
  endedAt: null,
  maxSessionSeconds: null,
  idleTimeoutSeconds: null,
  resolvedModel: null,
  goingAway: null,
  creditsLow: null,
  ended: null,
  refusal: null,
  turns: [],
  latencies: [],
  events: [],
  droppedEvents: 0,
  retries: 0,
  seq: 0,
};

export type SessionAction =
  | { type: "start"; at: number }
  | { type: "mic_blocked"; at: number; error: string }
  | { type: "granted"; at: number; resolvedModel: string; maxSessionSeconds: number; idleTimeoutSeconds: number }
  | { type: "waiting"; at: number; phase: "queued" | "warming"; code: string; retryAfterS: number | null }
  | { type: "connecting"; at: number; transport: Transport; note?: string }
  | { type: "server"; at: number; event: unknown }
  | { type: "client"; at: number; event: unknown }
  | { type: "closed"; at: number; code: number | null; reason: string }
  | { type: "refused"; at: number; refusal: Refusal }
  | { type: "note"; at: number; text: string; tone?: "warn" | "bad" }
  | { type: "reset" };

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
const str = (v: unknown): string => (typeof v === "string" ? v : "");
const num = (v: unknown): number | null => (typeof v === "number" && Number.isFinite(v) ? v : null);

const ACTIVE: ReadonlySet<Phase> = new Set(["checking", "queued", "warming", "connecting", "live"]);
export const isActive = (phase: Phase): boolean => ACTIVE.has(phase);

function log(state: SessionState, at: number, entry: Omit<LoggedEvent, "seq" | "t">): SessionState {
  const t = state.requestedAt === null ? 0 : Math.max(0, at - state.requestedAt);
  const events = [...state.events, { ...entry, seq: state.seq, t }];
  const over = events.length - MAX_EVENTS;
  return { ...state, seq: state.seq + 1, events: over > 0 ? events.slice(over) : events, droppedEvents: state.droppedEvents + Math.max(0, over) };
}

/** A short description shown beside an event name in the log. */
function describe(type: string, e: Record<string, unknown>): string {
  if (type === "semafore.latency") return `first_audio ${num(e.first_audio_ms) ?? "—"} ms · turn ${num(e.turn_ms) ?? "—"} ms`;
  if (type === "semafore.session.going_away") return `${str(e.reason)} · ${Math.round((num(e.time_left_ms) ?? 0) / 1000)} s left`;
  if (type === "semafore.credits.low") return `time_left ${Math.round((num(e.time_left_ms) ?? 0) / 1000)} s`;
  if (type === "error" && isRecord(e.error)) return `${str(e.error.code)} ${str(e.error.message)}`.trim();
  if (type === "response.done" && isRecord(e.response)) return `status=${str(e.response.status)}`;
  if (type === "session.created") return "clock starts";
  return "";
}

function upsertTurn(turns: readonly Turn[], id: string, patch: (t: Turn | undefined) => Turn): readonly Turn[] {
  const i = turns.findIndex((t) => t.id === id);
  if (i < 0) return [...turns, patch(undefined)];
  return turns.map((t, k) => (k === i ? patch(t) : t));
}

function onServer(state: SessionState, at: number, event: unknown): SessionState {
  if (!isRecord(event)) return log(state, at, { dir: "in", type: "invalid frame", meta: "not a JSON object", tone: "bad" });
  const type = str(event.type) || "unknown";
  const tone = type === "error" ? "bad" : type === "semafore.session.going_away" || type === "semafore.credits.low" || type === "semafore.warning" ? "warn" : undefined;
  let next = log(state, at, { dir: "in", type, meta: describe(type, event), tone, raw: event });
  switch (type) {
    case "session.created": {
      const session = isRecord(event.session) ? event.session : {};
      // The adapter puts the session's caps in session.capabilities (ADR-151 §5.3); x_semafore
      // is read too.
      const x = isRecord(session.x_semafore) ? session.x_semafore : {};
      const caps = isRecord(session.capabilities) ? session.capabilities : {};
      next = {
        ...next,
        phase: "live",
        liveAt: next.liveAt ?? at,
        maxSessionSeconds: num(caps.max_session_seconds) ?? num(x.max_session_seconds) ?? next.maxSessionSeconds,
        idleTimeoutSeconds: num(caps.idle_timeout_seconds) ?? num(x.idle_timeout_seconds) ?? next.idleTimeoutSeconds,
      };
      return { ...next, turns: [...next.turns, { id: `sys-${next.seq}`, role: "system", text: `Connected · ${next.resolvedModel ?? "model"} · ${next.transport ?? ""}`.trim(), done: true }] };
    }
    case "conversation.item.input_audio_transcription.completed":
      return { ...next, turns: upsertTurn(next.turns, `u-${str(event.item_id)}`, () => ({ id: `u-${str(event.item_id)}`, role: "user", text: str(event.transcript), done: true })) };
    case "response.output_audio_transcript.delta":
    case "response.output_text.delta": {
      const id = `m-${str(event.response_id)}`;
      return { ...next, turns: upsertTurn(next.turns, id, (t) => ({ id, role: "model", text: (t?.text ?? "") + str(event.delta), done: false, firstAudioMs: t?.firstAudioMs, cut: t?.cut })) };
    }
    case "response.output_audio_transcript.done":
    case "response.output_text.done": {
      const id = `m-${str(event.response_id)}`;
      const text = str(event.transcript) || str(event.text);
      return { ...next, turns: upsertTurn(next.turns, id, (t) => ({ id, role: "model", text: text || t?.text || "", done: true, firstAudioMs: t?.firstAudioMs, cut: t?.cut })) };
    }
    case "response.done": {
      const response = isRecord(event.response) ? event.response : {};
      const id = `m-${str(response.id)}`;
      const cancelled = str(response.status) === "cancelled" || str(response.status) === "incomplete";
      if (!next.turns.some((t) => t.id === id)) return next;
      return { ...next, turns: upsertTurn(next.turns, id, (t) => ({ ...(t as Turn), done: true, cut: cancelled || t?.cut === true })) };
    }
    case "semafore.latency": {
      const ms = num(event.first_audio_ms);
      if (ms === null) return next;
      const id = `m-${str(event.response_id)}`;
      const turns = next.turns.some((t) => t.id === id) ? upsertTurn(next.turns, id, (t) => ({ ...(t as Turn), firstAudioMs: ms })) : next.turns;
      return { ...next, turns, latencies: [...next.latencies, ms] };
    }
    case "semafore.session.going_away": {
      const left = num(event.time_left_ms) ?? 0;
      const reason = str(event.reason) || "going_away";
      return {
        ...next,
        goingAway: { reason, deadline: at + left },
        turns: [...next.turns, { id: `sys-${next.seq}`, role: "system", text: `semafore.session.going_away · ${reason} · ${Math.round(left / 1000)} s left`, done: true, tone: "warn" }],
      };
    }
    case "semafore.credits.low":
      return { ...next, creditsLow: { timeLeftMs: num(event.time_left_ms) ?? 0, at } };
    case "response.listen":
    case "overlap.decision":
      return { ...next, turns: [...next.turns, { id: `sys-${next.seq}`, role: "system", text: type === "response.listen" ? "model is listening" : `overlap: ${str(event.decision) || "decided"}`, done: true }] };
    default:
      return next;
  }
}

function onClient(state: SessionState, at: number, event: unknown): SessionState {
  if (!isRecord(event)) return state;
  const type = str(event.type) || "unknown";
  if (type === "input_audio_buffer.append") return state; // audio frames are not logged one by one
  let next = log(state, at, { dir: "out", type, meta: "", raw: event });
  if (type === "conversation.item.create" && isRecord(event.item)) {
    const content = Array.isArray(event.item.content) ? event.item.content : [];
    const text = content.map((c) => (isRecord(c) ? str(c.text) : "")).join("");
    if (text !== "") next = { ...next, turns: [...next.turns, { id: `u-text-${next.seq}`, role: "user", text, done: true }] };
  }
  if (type === "response.cancel") {
    const open = [...next.turns].reverse().find((t) => t.role === "model" && !t.done);
    if (open) next = { ...next, turns: next.turns.map((t) => (t.id === open.id ? { ...t, cut: true } : t)) };
  }
  return next;
}

export function sessionReducer(state: SessionState, action: SessionAction): SessionState {
  switch (action.type) {
    case "reset":
      return initialSession;
    case "start":
      return log({ ...initialSession, phase: "checking", requestedAt: action.at }, action.at, { dir: "local", type: "session requested", meta: "credit check · free" });
    case "mic_blocked":
      return log({ ...state, phase: "mic_blocked" }, action.at, { dir: "local", type: "getUserMedia({audio})", meta: action.error, tone: "bad" });
    case "granted":
      return log(
        { ...state, resolvedModel: action.resolvedModel, maxSessionSeconds: action.maxSessionSeconds, idleTimeoutSeconds: action.idleTimeoutSeconds },
        action.at,
        { dir: "local", type: "playground secret", meta: `${action.resolvedModel} · ${action.maxSessionSeconds} s cap · idle ${action.idleTimeoutSeconds} s` },
      );
    case "waiting":
      if (!isActive(state.phase)) return state;
      return log({ ...state, phase: action.phase, retries: state.retries + 1 }, action.at, {
        dir: "in",
        type: action.code,
        meta: action.retryAfterS === null ? "retrying · free" : `Retry-After ${action.retryAfterS} s · free`,
        tone: "warn",
      });
    case "connecting":
      if (!isActive(state.phase)) return state;
      return log({ ...state, phase: "connecting", transport: action.transport }, action.at, { dir: "out", type: action.transport === "webrtc" ? "POST /v1/realtime/calls" : "GET /v1/realtime (WebSocket)", meta: action.note ?? "" });
    case "server":
      if (state.phase === "ended" || state.phase === "refused" || state.phase === "ready") return state;
      return onServer(state, action.at, action.event);
    case "client":
      return onClient(state, action.at, action.event);
    case "closed": {
      if (state.phase === "ended" || state.phase === "refused" || state.phase === "ready") return state;
      const reason = action.reason || (action.code === 1000 ? "closed" : "client_disconnected");
      const next = log(state, action.at, { dir: "in", type: action.code === null ? "closed" : `close ${action.code}`, meta: reason, tone: action.code === 1000 || action.code === null ? undefined : "bad" });
      return { ...next, phase: "ended", endedAt: action.at, ended: { reason, code: action.code }, goingAway: null, turns: next.turns.map((t) => (t.done ? t : { ...t, done: true, cut: true })) };
    }
    case "refused": {
      if (state.phase === "ended") return state;
      const next = log(state, action.at, { dir: "in", type: `${action.refusal.status} ${action.refusal.code}`, meta: action.refusal.message, tone: "bad" });
      return { ...next, phase: "refused", refusal: action.refusal, endedAt: action.at };
    }
    case "note":
      return log(state, action.at, { dir: "local", type: action.text, meta: "", tone: action.tone });
  }
}

/** Connected seconds: from session.created to now or to the end. */
export function connectedSeconds(state: SessionState, now: number): number {
  if (state.liveAt === null) return 0;
  const end = state.endedAt ?? now;
  return Math.max(0, (end - state.liveAt) / 1000);
}

export function median(values: readonly number[]): number | null {
  if (values.length === 0) return null;
  const sorted = [...values].sort((a, b) => a - b);
  const mid = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? (sorted[mid] as number) : ((sorted[mid - 1] as number) + (sorted[mid] as number)) / 2;
}

/** m:ss, as the meter shows connected time. */
export function clock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}
