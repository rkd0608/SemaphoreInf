import type { ConsoleEvent } from "../api/schemas";
import type { Tone } from "./status";

/** Timeline dot colours in components.css. */
export type DotKind = "session" | "state" | "phase" | "other";

export interface Described {
  readonly text: string;
  readonly sub: string;
  readonly dot: DotKind;
}

const str = (v: unknown): string => (typeof v === "string" ? v : "");

// Codes the gateway and directory record when a session ends.
const REASONS: Readonly<Record<string, string>> = {
  closed: "closed normally",
  client_closed: "closed by the client",
  idle_timeout: "idle too long",
  max_duration: "reached its time limit",
  ended_by_org: "ended from the console or API",
  replica_lost: "its worker was lost",
  worker_lost: "its worker was lost",
  gateway_lost: "the gateway restarted",
  region_lost: "its region was lost",
  handshake_failed: "the app refused the connection",
  handshake_timeout: "the app did not answer in time",
  attach_timeout: "the client never attached",
  reconnect_timeout: "the client did not reconnect in time",
  relay_error: "the media relay failed",
  refused: "refused",
};

/** Says why a session ended, in words; unknown codes are shown as they are. */
export const endReason = (code: string | undefined): string => (code ? REASONS[code] ?? code.replace(/_/g, " ") : "");

const BAD_ENDS = new Set(["replica_lost", "worker_lost", "gateway_lost", "region_lost", "handshake_failed", "handshake_timeout", "relay_error"]);
export const endedBadly = (code: string | undefined): boolean => code !== undefined && BAD_ENDS.has(code);

const REPLICA: Readonly<Record<string, [string, DotKind]>> = {
  starting: ["App starting", "phase"],
  ready: ["App ready", "state"],
  draining: ["Draining", "phase"],
  recycling: ["Restarting after a session", "phase"],
  removed: ["Idle app stopped", "phase"],
  failed: ["App failed", "other"],
  lost: ["Worker lost", "other"],
  suspect: ["Worker stopped answering", "other"],
};

const WORKER: Readonly<Record<string, [string, DotKind]>> = {
  intent: ["Worker requested", "phase"],
  running: ["Worker started", "state"],
  unknown: ["Worker state unknown", "other"],
  terminating: ["Worker stopping", "phase"],
  terminated: ["Worker stopped", "phase"],
  failed: ["Worker could not start", "other"],
  absent: ["Worker was never created", "other"],
};

/** Turns an outbox event into one line of plain language for a timeline. */
export function describeEvent(e: ConsoleEvent): Described {
  const [family, what = ""] = e.kind.split(".");
  const f = e.fields;
  if (family === "session") {
    switch (what) {
      case "admitted":
        return { text: "Session admitted", sub: "a worker slot was reserved", dot: "session" };
      case "connected":
        return { text: "Session connected", sub: "", dot: "state" };
      case "moved":
        return { text: "Session moved to another worker", sub: "it kept its ID and limits", dot: "session" };
      case "ended":
        return { text: "Session ended", sub: endReason(str(f.reason)), dot: endedBadly(str(f.reason)) ? "other" : "phase" };
      case "deleted":
        return { text: "Session record removed", sub: "", dot: "other" };
    }
  }
  if (family === "replica") {
    const [text, dot] = REPLICA[what] ?? [`App ${what}`, "other" as DotKind];
    return { text, sub: what === "suspect" ? "the gateway is checking it" : "", dot };
  }
  if (family === "worker") {
    const [text, dot] = WORKER[what] ?? [`Worker ${what}`, "other" as DotKind];
    const reason = str(f.release_reason);
    return { text, sub: reason ? reason.replace(/_/g, " ") : "", dot };
  }
  return { text: e.kind, sub: "", dot: "other" };
}

const PHASE_TONES: Readonly<Record<string, Tone>> = {
  ready: "good",
  idle: "neutral",
  launching: "info",
  starting: "info",
  draining: "warn",
  suspect: "warn",
  stopping: "warn",
  stopped: "neutral",
  failed: "bad",
  lost: "bad",
};

export const phaseTone = (phase: string): Tone => PHASE_TONES[phase] ?? "neutral";
export const phaseLabel = (phase: string): string => (phase === "idle" ? "Ready, idle" : phase.charAt(0).toUpperCase() + phase.slice(1));

const REGIONS: Readonly<Record<string, string>> = {
  "us-east-1": "US East",
  "us-east-2": "US East (Ohio)",
  "us-west-2": "US West",
  "eu-west-1": "Europe West",
  "eu-north1": "Europe North",
  "eu-west1": "Europe West",
  "us-central1": "US Central",
};

/**
 * Where a worker runs, as a region name. Placements are "<account or project>/<region>/<subnet>";
 * the cloud itself is the platform's choice and not shown.
 */
export function workerRegion(placement: string | undefined): string {
  const region = (placement ?? "").split("/")[1] ?? "";
  return REGIONS[region] ?? (region === "" ? "—" : region);
}

/** A session state for display: a live session that has not connected yet is waiting. */
export function sessionState(s: { state: string; end_reason?: string; moved: boolean }): { label: string; tone: Tone } {
  if (s.state === "admitted") return { label: "Waiting", tone: "warn" };
  if (s.state === "connected") return { label: s.moved ? "Connected · moved" : "Connected", tone: "good" };
  return endedBadly(s.end_reason) ? { label: "Ended: error", tone: "bad" } : { label: "Ended", tone: "neutral" };
}

/**
 * A worker ID for display. Worker IDs are "<cluster>-<random hex>", so the start is the same for
 * every worker; the random tail tells them apart.
 */
export function workerId(id: string | undefined): string {
  if (!id) return "—";
  const tail = id.slice(id.lastIndexOf("-") + 1);
  return `w-${tail.slice(0, 6)}`;
}
