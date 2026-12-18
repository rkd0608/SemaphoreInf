// The live meter's figures (Plan 39 §9a): connected time against the session cap, cost so far at
// the frozen per-second price, credit left with the cut-off marked, and how long until the
// session stops by time or by credit. The browser computes these from the gateway's own figures
// (price, caps, the balance read at start); the billing read corrects them after each accrual.
import { costMicros } from "./catalog";

export interface MeterInput {
  readonly connectedS: number;
  readonly perMinuteMicros: number | null;
  /** The balance read just before the session started; null while unknown. */
  readonly startBalanceMicros: number | null;
  /** The newest balance read during the session, and the connected seconds at that read. */
  readonly latestBalance?: { readonly micros: number; readonly atConnectedS: number } | null;
  readonly floorMicros: number;
  readonly maxSessionSeconds: number | null;
  /** App-ref and test sessions are not charged per second. */
  readonly charged: boolean;
}

export interface MeterView {
  readonly costMicros: number;
  readonly creditLeftMicros: number | null;
  /** 0..1 of credit left above the floor, against the starting balance. */
  readonly creditRatio: number | null;
  /** Seconds until the session stops: the sooner of its cap and its credit cut-off. */
  readonly secondsLeft: number | null;
  readonly stopsBy: "time" | "credit" | null;
}

export function meterView(input: MeterInput): MeterView {
  const price = input.charged ? (input.perMinuteMicros ?? 0) : 0;
  const cost = costMicros(input.connectedS, price);
  let creditLeft: number | null = null;
  if (input.startBalanceMicros !== null && input.charged) {
    // Prefer the newest server balance and only add the cost since that read.
    const base = input.latestBalance ?? { micros: input.startBalanceMicros, atConnectedS: 0 };
    creditLeft = base.micros - (costMicros(input.connectedS, price) - costMicros(base.atConnectedS, price));
  } else if (input.startBalanceMicros !== null) {
    creditLeft = input.startBalanceMicros;
  }
  const span = input.startBalanceMicros === null ? 0 : input.startBalanceMicros - input.floorMicros;
  const creditRatio = creditLeft === null || span <= 0 ? null : Math.min(1, Math.max(0, (creditLeft - input.floorMicros) / span));
  const byTime = input.maxSessionSeconds === null ? null : Math.max(0, input.maxSessionSeconds - input.connectedS);
  const byCredit = creditLeft === null || price <= 0 ? null : Math.max(0, Math.floor(((creditLeft - input.floorMicros) * 60) / price));
  let secondsLeft: number | null = null;
  let stopsBy: MeterView["stopsBy"] = null;
  if (byTime !== null && (byCredit === null || byTime <= byCredit)) {
    secondsLeft = byTime;
    stopsBy = "time";
  } else if (byCredit !== null) {
    secondsLeft = byCredit;
    stopsBy = "credit";
  }
  return { costMicros: cost, creditLeftMicros: creditLeft, creditRatio, secondsLeft, stopsBy };
}

/** Minutes of talk a balance buys above the floor at a per-minute price ("about 5 minutes"). */
export function minutesOfTalk(balanceMicros: number, floorMicros: number, perMinuteMicros: number | null): number | null {
  if (perMinuteMicros === null || perMinuteMicros <= 0) return null;
  return Math.max(0, Math.floor((balanceMicros - floorMicros) / perMinuteMicros));
}

/** The credit-low line shows once about five minutes of talk are left (ADR-151 §11.4). */
export const LOW_CREDIT_SECONDS = 300;
