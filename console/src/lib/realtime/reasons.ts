// Plain-words copy for the typed end reasons (ADR-151 §8.3) and the refusals the playground can
// meet before a session starts (ADR-151 §7.1, R3's modes.go, R4's playground refusals). The UI
// shows the code beside the words, so the copy never hides what the API said.

export interface ReasonCopy {
  readonly title: string;
  readonly body: string;
  readonly charged: boolean;
}

export const END_REASONS: Readonly<Record<string, ReasonCopy>> = {
  closed: { title: "Session ended", body: "The session was closed normally.", charged: true },
  client_disconnected: { title: "Disconnected", body: "This browser lost the connection. You were charged up to the disconnect.", charged: true },
  max_duration: { title: "Session ended: time limit", body: "The session reached its length limit. Start another whenever you like.", charged: true },
  idle_timeout: { title: "Session ended: silence", body: "No sound from you for the idle limit, so the session ended to save your credit.", charged: true },
  ended_by_org: { title: "Ended from the console or API", body: "Someone in your organization ended this session.", charged: true },
  gateway_shutdown: { title: "Session ended: maintenance", body: "The gateway restarted. You were charged up to the last confirmed moment.", charged: true },
  upstream_disconnected: { title: "The model disconnected", body: "The model's replica closed the connection. You were charged up to the last confirmed moment.", charged: true },
  replica_lost: { title: "The model's replica was lost", body: "You were charged up to the last confirmed moment. Start a new session to continue.", charged: true },
  gateway_lost: { title: "The gateway was lost", body: "You were charged up to the last confirmed moment.", charged: true },
  authority_lost: { title: "The session lost its authority", body: "You were charged up to the last confirmed moment.", charged: true },
  insufficient_credit: { title: "Session ended: credit used up", body: "Your credit reached its cut-off. Free credit is never overdrawn; add credit to keep talking.", charged: true },
  drain: { title: "Session ended: urgent maintenance", body: "The replica had to drain. Start a new session; it will land on a healthy replica.", charged: true },
  model_error: { title: "The model failed", body: "The engine reported an error. If it failed before answering, nothing was charged.", charged: true },
  unjoined: { title: "Session never started", body: "No audio or event arrived from this browser in time, so the session was not opened. Nothing was charged.", charged: false },
};

export function endReason(reason: string): ReasonCopy {
  return END_REASONS[reason] ?? { title: "Session ended", body: `The session ended (${reason}).`, charged: true };
}

export type RefusalKind = "wait" | "limit" | "credit" | "licence" | "paused" | "busy" | "error";

export interface RefusalCopy {
  readonly kind: RefusalKind;
  readonly title: string;
  readonly body: string;
  /** The playground retries these by itself, showing a free waiting state. */
  readonly retry: boolean;
}

export const REFUSALS: Readonly<Record<string, RefusalCopy>> = {
  capacity_starting: { kind: "wait", title: "The model is starting", body: "A replica is warming up for you. Waiting is free; the clock starts when the model answers.", retry: true },
  capacity_busy: { kind: "wait", title: "Waiting for a free slot", body: "Every warm replica is busy. Waiting is free.", retry: true },
  queue_full: { kind: "wait", title: "Waiting for a free slot", body: "Too many sessions are waiting for this model. Waiting is free.", retry: true },
  playground_capacity: { kind: "wait", title: "The playground is busy", body: "Paying sessions are admitted first under load, so free sessions wait. Waiting is free.", retry: true },
  overloaded: { kind: "wait", title: "The gateway is busy", body: "Retrying shortly. Waiting is free.", retry: true },
  concurrency_limit_reached: { kind: "limit", title: "You already have a live session", body: "Free-credit accounts can hold one live playground session at a time, and organizations 20. End the other session, then start again.", retry: false },
  playground_limit_reached: { kind: "limit", title: "Too many playground sessions from this network", body: "This network already holds the most free playground sessions at once. Try again in a little while.", retry: false },
  playground_daily_limit: { kind: "limit", title: "Today's 30 free minutes are used", body: "Free-credit accounts get 30 playground minutes a day. They come back at 00:00 UTC; adding credit removes the limit.", retry: false },
  free_playground_closed: { kind: "paused", title: "The free playground is paused until tomorrow", body: "Free sessions hit today's safety ceiling, so new ones are paused until 00:00 UTC. Your credit is safe. Samples, benchmarks and test mode still work, and paying accounts are not affected.", retry: false },
  start_limit_reached: { kind: "limit", title: "Today's start request is used", body: "This model is asleep and free-credit accounts can start one sleeping model a day. The next one is available at 00:00 UTC; adding credit removes the limit. If someone else starts it, you can join.", retry: false },
  start_unavailable: { kind: "paused", title: "This model can't be started right now", body: "Its start-on-request budget for this month is used up. Starts resume next month, or deploy a dedicated copy.", retry: false },
  insufficient_credit: { kind: "credit", title: "Not enough credit", body: "Your credit doesn't cover 60 seconds of this model. Add credit to start a session.", retry: false },
  spend_limit_reached: { kind: "credit", title: "Monthly spend limit reached", body: "Your organization's monthly limit is reached. An owner can raise it on the Billing page.", retry: false },
  model_not_licensed_for_api: { kind: "licence", title: "Not licensed for API use", body: "This model's licence allows the playground and benchmarks only.", retry: false },
  model_playground_only: { kind: "licence", title: "Playground only", body: "This model is available in the playground only.", retry: false },
  model_not_found: { kind: "error", title: "Model not found", body: "The model does not exist, or your organization can't use it.", retry: false },
  model_not_realtime: { kind: "error", title: "This app doesn't speak realtime", body: "The app does not declare session.realtime_adapter, so it can't open a realtime session.", retry: false },
  model_retired: { kind: "error", title: "This revision is retired", body: "Pick the current revision of the model.", retry: false },
  test_key_model: { kind: "error", title: "Test keys open test models only", body: "Use semafore/echo, semafore/fake-turn or semafore/fake-duplex in test mode.", retry: false },
  test_rate_limited: { kind: "limit", title: "Slow down", body: "Test sessions are limited to about 10 a minute.", retry: false },
  invalid_grant: { kind: "error", title: "The session secret was refused", body: "It expired or was already used. Start a new session.", retry: false },
};

export function refusalCopy(code: string, message?: string): RefusalCopy {
  return REFUSALS[code] ?? { kind: "error", title: "The session could not start", body: message && message !== "" ? message : `The API refused the session (${code}).`, retry: false };
}

/** Refusals that keep a session waiting map to the visible state: starting is warming, else queued. */
export function waitingPhase(code: string): "queued" | "warming" {
  return code === "capacity_starting" ? "warming" : "queued";
}

/** "00:00 UTC" style reset time for limits that reset daily. */
export function nextUtcMidnight(now: Date): Date {
  return new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate() + 1));
}
