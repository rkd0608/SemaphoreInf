import { ApiError, seg, type Client } from "./client";
import { usageReport, type UsageReport } from "./schemas";
import { toApiTime } from "../lib/time";

export interface UsageQuery {
  readonly from: number;
  readonly to: number;
  readonly app?: string;
}

// The API refuses a window with more than 1000 sessions. Halving twice covers a window four
// times that size in at most seven requests; beyond that the user narrows by app.
const MAX_SPLIT_DEPTH = 2;

export function usageReportPath(org: string, q: UsageQuery, csv = false): string {
  const params = new URLSearchParams({ from: toApiTime(q.from), to: toApiTime(q.to) });
  if (q.app) params.set("app", q.app);
  return `/v1/orgs/${seg(org)}/usage/report${csv ? ".csv" : ""}?${params.toString()}`;
}

function merge(a: UsageReport, b: UsageReport): UsageReport {
  return {
    from: a.from,
    to: b.to,
    app: a.app,
    session_count: a.session_count + b.session_count,
    session_minutes: a.session_minutes + b.session_minutes,
    sessions: [...a.sessions, ...b.sessions],
    unconnected_count: a.unconnected_count + b.unconnected_count,
    unconnected: [...a.unconnected, ...b.unconnected],
  };
}

export async function fetchUsageReport(client: Client, org: string, q: UsageQuery, signal?: AbortSignal, depth = 0): Promise<UsageReport> {
  try {
    const report = await client.get(usageReportPath(org, q), usageReport, signal);
    return depth === 0 ? report : { ...report, from: toApiTime(q.from), to: toApiTime(q.to) };
  } catch (error) {
    const splittable = error instanceof ApiError && error.kind === "too_large" && depth < MAX_SPLIT_DEPTH && q.to - q.from >= 2;
    if (!splittable) throw error;
    const mid = q.from + Math.floor((q.to - q.from) / 2);
    const first = await fetchUsageReport(client, org, { ...q, to: mid }, signal, depth + 1);
    const second = await fetchUsageReport(client, org, { ...q, from: mid }, signal, depth + 1);
    return merge(first, second);
  }
}
