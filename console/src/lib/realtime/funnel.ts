// The seven funnel events of Plan 39 §9a. The console had no telemetry, so this is a small typed
// emitter: each event goes to a window CustomEvent ("semafore:funnel") and, with VITE_SEMA_FUNNEL=1,
// to the API's POST /v1/orgs/{org}/funnel (signed-in users only; the API keeps a hash of the user
// and dedupes per day). "First" events are sent once per organization per browser. Nothing
// personal is sent: the event name and the model ref only.

export const FUNNEL_EVENTS = [
  "model_page_view",
  "first_playground_session",
  "get_code_copy",
  "key_created",
  "first_api_session",
  "first_top_up",
  "dedicated_deployed",
] as const;
export type FunnelEvent = (typeof FUNNEL_EVENTS)[number];

/** Events counted once per organization (the rest are counted every time). */
const ONCE: ReadonlySet<FunnelEvent> = new Set(["first_playground_session", "first_api_session", "first_top_up"]);

export interface FunnelRecord {
  readonly event: FunnelEvent;
  readonly org: string | null;
  readonly model?: string;
  readonly at: string;
}

export interface FunnelSink {
  readonly seen: (key: string) => boolean;
  readonly mark: (key: string) => void;
  readonly send: (record: FunnelRecord) => void;
}

const STORE_PREFIX = "semafore.funnel.";

/** The API's funnel route for an organization, or null for an anonymous visitor. */
export function funnelBeaconPath(org: string | null): string | null {
  return org && /^[A-Za-z0-9_-]{1,80}$/.test(org) ? `/v1/orgs/${org}/funnel` : null;
}

/** The browser sink: localStorage for "once", a DOM event, and the API beacon when enabled. */
export function browserSink(beacon: boolean): FunnelSink {
  const storage = (): Storage | null => {
    try {
      return typeof window === "undefined" ? null : window.localStorage;
    } catch {
      return null;
    }
  };
  return {
    seen: (key) => storage()?.getItem(STORE_PREFIX + key) === "1",
    mark: (key) => storage()?.setItem(STORE_PREFIX + key, "1"),
    send: (record) => {
      if (typeof window === "undefined") return;
      window.dispatchEvent(new CustomEvent("semafore:funnel", { detail: record }));
      const path = beacon ? funnelBeaconPath(record.org) : null;
      if (path && typeof navigator.sendBeacon === "function") {
        navigator.sendBeacon(path, new Blob([JSON.stringify({ event: record.event, ...(record.model ? { model: record.model } : {}) })], { type: "application/json" }));
      }
    },
  };
}

/** Emits one event; returns false when a once-only event was already sent for this org. */
export function emitFunnel(sink: FunnelSink, event: FunnelEvent, org: string | null, model?: string, now: Date = new Date()): boolean {
  if (ONCE.has(event)) {
    const key = `${event}:${org ?? "anonymous"}`;
    if (sink.seen(key)) return false;
    sink.mark(key);
  }
  sink.send({ event, org, ...(model ? { model } : {}), at: now.toISOString() });
  return true;
}

let defaultSink: FunnelSink | null = null;

/** The app's funnel: emit("model_page_view", org, model). */
export function funnel(event: FunnelEvent, org: string | null, model?: string): boolean {
  defaultSink ??= browserSink(import.meta.env.VITE_SEMA_FUNNEL === "1");
  return emitFunnel(defaultSink, event, org, model);
}
