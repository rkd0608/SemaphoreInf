// Test mode's forced outcomes (Plan 39 §9a; semafore-realtime simulate.py): the picker's options
// and what production would send, so a test doubles as documentation.

export const SIMULATE_OUTCOMES = ["none", "concurrency_limit_reached", "insufficient_credit", "credits_low", "going_away", "model_error", "unjoined", "idle_timeout"] as const;
export type SimulateOutcome = (typeof SIMULATE_OUTCOMES)[number];

export interface SimulateChoice {
  readonly outcome: SimulateOutcome;
  readonly afterS: number;
}

export interface SimulateInfo {
  readonly label: string;
  /** What the client sees, in order. */
  readonly expect: string;
  readonly usesAfter: boolean;
}

export const SIMULATE_INFO: Readonly<Record<SimulateOutcome, SimulateInfo>> = {
  none: { label: "Normal session", expect: "session.created, then your conversation.", usesAfter: false },
  concurrency_limit_reached: { label: "Concurrency limit", expect: "HTTP 429 concurrency_limit_reached before the session opens, Retry-After: 1.", usesAfter: false },
  insufficient_credit: { label: "Credit runs out", expect: "After 0 s: HTTP 402 before the session. After N s: semafore.session.going_away (insufficient_credit) 10 s before, then close 1008 insufficient_credit.", usesAfter: true },
  credits_low: { label: "Credit low warning", expect: "semafore.credits.low with time_left_ms 300000 at N s; the session goes on.", usesAfter: true },
  going_away: { label: "Urgent drain", expect: "semafore.session.going_away (drain, 120 s) at N s, then close 1001 drain.", usesAfter: true },
  model_error: { label: "Model error", expect: "After 0 s: close 1011 model_error with no session.created (not billed). After N s: error then close 1011.", usesAfter: true },
  unjoined: { label: "Unjoined", expect: "close 1008 unjoined at N s (default: the first-event timeout). Not billed.", usesAfter: true },
  idle_timeout: { label: "Idle timeout", expect: "close 1008 idle_timeout at N s, whatever you do.", usesAfter: true },
};

/** The x_semafore.simulate value for a test grant, or null for a normal session. */
export function simulateValue(choice: SimulateChoice): { outcome: string; after_s?: number } | null {
  if (choice.outcome === "none") return null;
  const after = Math.max(0, Math.min(86_400, Math.round(choice.afterS)));
  return SIMULATE_INFO[choice.outcome].usesAfter && after > 0 ? { outcome: choice.outcome, after_s: after } : { outcome: choice.outcome };
}

/** The public CPU fakes test keys may open. */
export const TEST_MODELS = ["semafore/echo", "semafore/fake-turn", "semafore/fake-duplex"] as const;

export const TEST_KEY = /^svc_test_[A-Za-z0-9_-]{16,}$/;
