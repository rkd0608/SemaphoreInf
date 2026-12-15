import { seg, type Client } from "./client";
import { usageReport, type UsageReport } from "./schemas";
import { toApiTime } from "../lib/time";

export interface UsageQuery {
  readonly from: number;
  readonly to: number;
  readonly app?: string;
}

export function usageReportPath(org: string, q: UsageQuery, csv = false): string {
  const params = new URLSearchParams({ from: toApiTime(q.from), to: toApiTime(q.to) });
  if (q.app) params.set("app", q.app);
  if (!csv) params.set("page", "1");
  return `/v1/orgs/${seg(org)}/usage/report${csv ? ".csv" : ""}?${params.toString()}`;
}

export async function fetchUsageReport(client: Client, org: string, q: UsageQuery, signal?: AbortSignal): Promise<UsageReport> {
  const path = usageReportPath(org, q);
  let cursor = "";
  let merged: UsageReport | undefined;
  const seen = new Set<string>();
  do {
    const page = await client.get(path + (cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""), usageReport, signal);
    if (!merged) merged = { ...page, sessions: [...page.sessions], unconnected: [...page.unconnected] };
    else {
      merged.session_count += page.session_count;
      merged.session_minutes += page.session_minutes;
      merged.unconnected_count += page.unconnected_count;
      merged.sessions.push(...page.sessions);
      merged.unconnected.push(...page.unconnected);
    }
    cursor = page.next_cursor ?? "";
    if (cursor && seen.has(cursor)) throw new Error("Usage pagination did not advance");
    if (cursor) seen.add(cursor);
  } while (cursor);
  return { ...merged!, next_cursor: undefined };
}
