import type { AppStatus, UsageSession } from "../api/schemas";

export interface FleetSummary {
  readonly apps: number;
  readonly openSessions: number;
  readonly readyReplicas: number;
  readonly startingReplicas: number;
  readonly availableSlots: number;
  /** open / (open + available); null when there is no capacity to measure against. */
  readonly slotUse: number | null;
  readonly attention: number;
}

const sum = (values: readonly number[]): number => values.reduce((a, b) => a + b, 0);

/** Why an app needs a look, or null when it is serving normally. */
export function attentionReason(app: AppStatus): string | null {
  switch (app.traffic_phase) {
    case "suspended":
      return "Suspended";
    case "draining":
      return "Draining sessions";
    case "cleanup_pending":
      return "Waiting on worker cleanup";
    case "paused":
      return null;
  }
  if (app.desired_revision_id !== "" && app.desired_revision_id !== app.active_revision_id) return "Rollout in progress";
  if (app.ready_replicas === 0) return "No ready replica";
  return null;
}

export function fleetSummary(apps: readonly AppStatus[]): FleetSummary {
  const openSessions = sum(apps.map((a) => a.open_sessions));
  const availableSlots = sum(apps.map((a) => a.available_slots));
  const capacity = openSessions + availableSlots;
  return {
    apps: apps.length,
    openSessions,
    readyReplicas: sum(apps.map((a) => a.ready_replicas)),
    startingReplicas: sum(apps.map((a) => a.starting_replicas)),
    availableSlots,
    slotUse: capacity === 0 ? null : openSessions / capacity,
    attention: apps.filter((a) => attentionReason(a) !== null).length,
  };
}

export interface Bucket {
  readonly start: number;
  readonly end: number;
  readonly sessions: number;
  readonly minutes: number;
}

/**
 * Groups settled sessions by the bucket containing ended_at, start inclusive and end exclusive.
 * This is the rule the usage report uses to place a session in a window.
 */
export function bucketSeries(sessions: readonly UsageSession[], from: number, to: number, step: number): Bucket[] {
  if (!(to > from) || !(step > 0)) return [];
  const count = Math.ceil((to - from) / step);
  const totals = Array.from({ length: count }, () => ({ sessions: 0, minutes: 0 }));
  for (const s of sessions) {
    const ended = Date.parse(s.ended_at);
    if (Number.isNaN(ended) || ended < from || ended >= to) continue;
    const slot = totals[Math.floor((ended - from) / step)];
    if (slot === undefined) continue;
    slot.sessions += 1;
    slot.minutes += s.session_minutes;
  }
  return totals.map((t, i) => ({ start: from + i * step, end: Math.min(from + (i + 1) * step, to), ...t }));
}

/** Nearest-rank percentile of an unsorted list; null when empty. */
export function percentile(values: readonly number[], p: number): number | null {
  if (values.length === 0) return null;
  const sorted = [...values].sort((a, b) => a - b);
  const rank = Math.min(sorted.length, Math.max(1, Math.ceil(p * sorted.length)));
  return sorted[rank - 1] ?? null;
}

export interface DurationStats {
  readonly count: number;
  readonly p50: number | null;
  readonly p95: number | null;
  readonly mean: number | null;
  readonly max: number | null;
}

export function durationStats(sessions: readonly UsageSession[]): DurationStats {
  const minutes = sessions.map((s) => s.session_minutes);
  if (minutes.length === 0) return { count: 0, p50: null, p95: null, mean: null, max: null };
  return {
    count: minutes.length,
    p50: percentile(minutes, 0.5),
    p95: percentile(minutes, 0.95),
    mean: sum(minutes) / minutes.length,
    max: Math.max(...minutes),
  };
}

/** Largest number of overlapping [started_at, ended_at) intervals. */
export function peakConcurrency(sessions: readonly UsageSession[]): number {
  const edges = sessions
    .flatMap((s) => [
      { at: Date.parse(s.started_at), delta: 1 },
      { at: Date.parse(s.ended_at), delta: -1 },
    ])
    .filter((e) => !Number.isNaN(e.at))
    // Ends sort before starts at the same instant: the interval end is exclusive.
    .sort((a, b) => a.at - b.at || a.delta - b.delta);
  let live = 0;
  let peak = 0;
  for (const e of edges) {
    live += e.delta;
    peak = Math.max(peak, live);
  }
  return peak;
}

export interface GroupTotal {
  readonly key: string;
  readonly sessions: number;
  readonly minutes: number;
  readonly share: number;
}

export function groupTotals(sessions: readonly UsageSession[], keyOf: (s: UsageSession) => string): GroupTotal[] {
  const groups = new Map<string, { sessions: number; minutes: number }>();
  for (const s of sessions) {
    const key = keyOf(s);
    const prev = groups.get(key) ?? { sessions: 0, minutes: 0 };
    groups.set(key, { sessions: prev.sessions + 1, minutes: prev.minutes + s.session_minutes });
  }
  return [...groups.entries()]
    .map(([key, g]) => ({ key, ...g, share: g.sessions / sessions.length }))
    .sort((a, b) => b.sessions - a.sessions || a.key.localeCompare(b.key));
}

/** Share of admissions that never connected; null when there were no admissions. */
export function unconnectedShare(sessions: number, unconnected: number): number | null {
  const admissions = sessions + unconnected;
  return admissions === 0 ? null : unconnected / admissions;
}
