// The seven funnel events of Plan 39 §9a. The console had no telemetry, so this is a small typed
// emitter: each event goes to a window CustomEvent ("semafore:funnel") and to a beacon URL when
// one is configured. "First" events are sent once per organization per browser. Nothing personal
// is sent: the org id, the model ref and the event name only.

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

/** The browser sink: localStorage for "once", a DOM event, and an optional beacon. */
export function browserSink(beaconUrl: string | undefined): FunnelSink {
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
      if (beaconUrl && beaconUrl.startsWith("/") && !beaconUrl.startsWith("//") && typeof navigator.sendBeacon === "function") {
        navigator.sendBeacon(beaconUrl, new Blob([JSON.stringify(record)], { type: "application/json" }));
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
  defaultSink ??= browserSink(import.meta.env.VITE_SEMA_FUNNEL_URL);
  return emitFunnel(defaultSink, event, org, model);
}
