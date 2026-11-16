export type Tone = "good" | "warn" | "bad" | "info" | "neutral";

const TONES: Readonly<Record<string, Tone>> = {
  serving: "good",
  ready: "good",
  promoted: "good",
  active: "good",
  ok: "good",
  succeeded: "good",
  redeemed: "good",
  warming: "info",
  staged: "info",
  starting: "info",
  pending: "info",
  paused: "warn",
  draining: "warn",
  cleanup_pending: "warn",
  archiving: "warn",
  suspended: "bad",
  failed: "bad",
  denied: "bad",
  error: "bad",
  revoked: "bad",
  cancelled: "neutral",
  superseded: "neutral",
  expired: "neutral",
  archived: "neutral",
  removed: "neutral",
};

/** Audit results the API records for an action that went through. */
export const succeeded = (result: string): boolean => result === "succeeded" || result === "ok";

export const toneOf = (state: string): Tone => TONES[state] ?? "neutral";
