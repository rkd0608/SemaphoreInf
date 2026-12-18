// Pure helpers for the realtime model catalog (Plan 39 R5, ADR-152): what a licence class allows,
// warm/asleep state, prices per connected minute and the dedicated break-even. Amounts are
// integer micro-USD (ADR-108).
import type { LicenceClass, RealtimeEntry } from "../../api/realtimeSchemas";
import type { Tone } from "../status";

const MICROS = 1_000_000;
/** Hours in an average month, as the break-even calculator counts them. */
export const HOURS_PER_MONTH = 730;

export interface ModelRef {
  readonly owner: string;
  readonly name: string;
  readonly revision: string | null;
}

const PART = /^[a-z0-9][a-z0-9._-]{0,63}$/;
const DATE = /^\d{4}-\d{2}-\d{2}$/;

/** owner/name[@YYYY-MM-DD], lower case, as ADR-151 §3 writes catalog refs. Null when invalid. */
export function parseModelRef(raw: string): ModelRef | null {
  const [path = "", revision, extra] = raw.split("@");
  if (extra !== undefined || (revision !== undefined && !DATE.test(revision))) return null;
  const [owner = "", name = "", more] = path.split("/");
  if (more !== undefined || !PART.test(owner) || !PART.test(name)) return null;
  return { owner, name, revision: revision ?? null };
}

/** The pinned ref Get code uses: owner/name@revision, or the alias when no revision is known. */
export function pinnedRef(model: Pick<RealtimeEntry, "id" | "revision">): string {
  return model.revision ? `${model.id}@${model.revision}` : model.id;
}

export interface LicenceView {
  readonly cls: LicenceClass;
  readonly label: string;
  readonly tone: Tone;
  /** API keys, API grants and Get code. */
  readonly api: boolean;
  /** Deploy dedicated. */
  readonly dedicated: boolean;
  readonly playground: boolean;
  /** Why the API is closed, in plain words; null when it is open. */
  readonly reason: string | null;
  /** The code the API refuses with, so the console names the same thing. */
  readonly refusalCode: string | null;
}

const KNOWN = new Set<string>(["commercial", "commercial_conditions", "needs_agreement", "non_commercial", "needs_review"]);

/** ADR-152 §5 (amended): what each licence class allows, and how the console says so. */
export function licenceView(rawClass: string | undefined, playgroundAllowed: boolean): LicenceView {
  // An unknown or missing class is treated as the strictest intake state, never as open.
  const cls = (rawClass !== undefined && KNOWN.has(rawClass) ? rawClass : "needs_review") as LicenceClass;
  switch (cls) {
    case "commercial":
      return { cls, label: "Commercial", tone: "good", api: true, dedicated: true, playground: true, reason: null, refusalCode: null };
    case "commercial_conditions":
      return { cls, label: "Commercial, with conditions", tone: "good", api: true, dedicated: true, playground: true, reason: null, refusalCode: null };
    case "needs_agreement":
      return {
        cls,
        label: "Playground only: hosting agreement pending",
        tone: "warn",
        api: false,
        dedicated: false,
        playground: playgroundAllowed,
        reason: "This licence needs a written hosting agreement with the publisher. We are working on it; until it is recorded the model is open in the playground and benchmarks only.",
        refusalCode: "model_not_licensed_for_api",
      };
    case "non_commercial":
      return {
        cls,
        label: "Non-commercial: playground only",
        tone: "warn",
        api: false,
        dedicated: false,
        playground: playgroundAllowed,
        reason: "The publisher's licence allows research and non-commercial use only, so the API and dedicated deploys are closed. Paying does not change this.",
        refusalCode: "model_not_licensed_for_api",
      };
    case "needs_review":
      return {
        cls,
        label: "Licence under review",
        tone: "warn",
        api: false,
        dedicated: false,
        playground: playgroundAllowed,
        reason: "We have not finished reviewing this model's licence. Until then it is open in the playground and benchmarks only.",
        refusalCode: "model_not_licensed_for_api",
      };
  }
}

export type Temperature = "warm" | "cold" | "starting" | "soon";

export interface Availability {
  readonly temp: Temperature;
  readonly label: string;
}

/** Warm / asleep / starting, from availability (gap C1) when sent, else replica_state. */
export function availability(model: Pick<RealtimeEntry, "replica_state" | "start_on_request" | "test_mode" | "availability" | "revision">): Availability {
  if (!model.revision) return { temp: "soon", label: "Coming soon" };
  if (model.test_mode) return { temp: "warm", label: "CPU · always on" };
  const eta = model.availability?.eta_seconds;
  const mins = eta != null && eta > 0 ? `~${Math.max(1, Math.round(eta / 60))} min` : "~20 min";
  const state = model.availability?.state ?? model.replica_state;
  if (state === "warm") return { temp: "warm", label: "Warm · instant" };
  if (state === "starting") return { temp: "starting", label: `Starting · ${mins}` };
  return { temp: "cold", label: model.start_on_request ? `Asleep · starts on request, ${mins}` : `Asleep · ${mins}` };
}

/** Price per connected minute in micro-USD, or null when the model is not priced per minute. */
export function microsPerMinute(model: Pick<RealtimeEntry, "price">): number | null {
  const price = model.price;
  if (price === null) return null;
  if (/^(session |connected )?minute$/i.test(price.unit.trim())) return price.micros_per_unit;
  if (/^(session |connected )?second$/i.test(price.unit.trim())) return price.micros_per_unit * 60;
  return null;
}

/** What `seconds` of connected time cost at a per-minute price, rounded up to whole micro-USD. */
export function costMicros(seconds: number, perMinuteMicros: number): number {
  if (seconds <= 0 || perMinuteMicros <= 0) return 0;
  return Math.ceil((Math.floor(seconds) * perMinuteMicros) / 60);
}

export interface BreakEven {
  /** Per-minute cost of the month's minutes on the shared catalog model. */
  readonly sharedMicros: number;
  /** Replicas needed to carry the month's peak concurrency, and their monthly cost. */
  readonly replicas: number;
  readonly dedicatedMicros: number;
  /** Minutes a month at which one replica costs the same as per-minute billing. */
  readonly breakEvenMinutes: number;
  readonly cheaper: "shared" | "dedicated" | "even";
}

/**
 * Shared per-minute billing against dedicated replicas billed per hour. Peak concurrency sets the
 * replica count; minutes set the shared cost.
 */
export function breakEven(input: { minutesPerMonth: number; peakConcurrent: number; perMinuteMicros: number; replicaMicrosPerHour: number; sessionsPerReplica: number }): BreakEven {
  const minutes = Math.max(0, input.minutesPerMonth);
  const sharedMicros = Math.round(minutes * input.perMinuteMicros);
  const replicas = Math.max(1, Math.ceil(Math.max(1, input.peakConcurrent) / Math.max(1, input.sessionsPerReplica)));
  const dedicatedMicros = replicas * input.replicaMicrosPerHour * HOURS_PER_MONTH;
  const breakEvenMinutes = input.perMinuteMicros > 0 ? Math.ceil((input.replicaMicrosPerHour * HOURS_PER_MONTH) / input.perMinuteMicros) : Infinity;
  const cheaper = sharedMicros === dedicatedMicros ? "even" : sharedMicros < dedicatedMicros ? "shared" : "dedicated";
  return { sharedMicros, replicas, dedicatedMicros, breakEvenMinutes, cheaper };
}

/** "$0.06" per minute with enough digits for sub-cent prices. */
export function perMinuteLabel(micros: number | null): string {
  if (micros === null) return "Not priced yet";
  const dollars = micros / MICROS;
  const digits = dollars >= 0.1 ? 2 : dollars >= 0.01 ? 3 : 4;
  return `$${dollars.toFixed(digits)}/min`;
}

const APP_NAME = /^[a-z][a-z0-9-]{1,62}[a-z0-9]$/;

/** An app name a dedicated copy may take (the console's existing app name rule, plus a length). */
export function validAppName(name: string): boolean {
  return APP_NAME.test(name) && !name.includes("--") && !name.startsWith("catalog-");
}

/** A suggested app name for a dedicated copy: model name, kebab-cased. */
export function suggestAppName(model: Pick<RealtimeEntry, "id">): string {
  const base = (model.id.split("/")[1] ?? "voice").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
  const name = `${base}-dedicated`.slice(0, 60).replace(/-+$/, "");
  return validAppName(name) ? name : "voice-dedicated";
}
