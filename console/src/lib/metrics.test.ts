import { describe, expect, it } from "vitest";
import {
  attentionReason,
  bucketSeries,
  durationStats,
  fleetSummary,
  groupTotals,
  peakConcurrency,
  percentile,
  unconnectedShare,
} from "./metrics";
import type { AppStatus, UsageSession } from "../api/schemas";

const app = (over: Partial<AppStatus>): AppStatus => ({
  app: "a",
  version: 1,
  spec_sha256: "x",
  state: "active",
  active_revision_id: "rev_1",
  desired_revision_id: "rev_1",
  admission_mode: "open",
  traffic_phase: "serving",
  open_sessions: 0,
  ready_replicas: 1,
  starting_replicas: 0,
  available_slots: 1,
  session_path: "/v1/apps/a/sessions",
  ...over,
});

const session = (id: string, start: string, end: string, over: Partial<UsageSession> = {}): UsageSession => ({
  session_id: id,
  org_id: "org_1",
  app: "a",
  revision_id: "rev_1",
  replica_id: "r1",
  started_at: start,
  ended_at: end,
  end_reason: "client_closed",
  session_minutes: (Date.parse(end) - Date.parse(start)) / 60000,
  ...over,
});

describe("fleetSummary", () => {
  it("sums live values and derives slot use", () => {
    const s = fleetSummary([
      app({ open_sessions: 3, available_slots: 1, ready_replicas: 2 }),
      app({ app: "b", open_sessions: 1, available_slots: 3, starting_replicas: 1 }),
    ]);
    expect(s).toEqual({ apps: 2, openSessions: 4, readyReplicas: 3, startingReplicas: 1, availableSlots: 4, slotUse: 0.5, attention: 0 });
  });
  it("reports no capacity as null slot use", () => {
    expect(fleetSummary([app({ open_sessions: 0, available_slots: 0 })]).slotUse).toBeNull();
    expect(fleetSummary([]).slotUse).toBeNull();
  });
});

describe("attentionReason", () => {
  it.each([
    [app({}), null],
    [app({ traffic_phase: "suspended" }), "Suspended"],
    [app({ traffic_phase: "draining" }), "Draining sessions"],
    [app({ traffic_phase: "cleanup_pending" }), "Waiting on worker cleanup"],
    [app({ desired_revision_id: "rev_2" }), "Rollout in progress"],
    [app({ ready_replicas: 0 }), "No ready replica"],
    [app({ ready_replicas: 0, traffic_phase: "paused" }), null],
  ])("classifies %#", (a, want) => {
    expect(attentionReason(a)).toBe(want);
  });
});

describe("bucketSeries", () => {
  const from = Date.parse("2026-11-01T00:00:00Z");
  const day = 86_400_000;
  it("groups by the bucket containing ended_at with inclusive start and exclusive end", () => {
    const rows = [
      session("1", "2026-10-31T23:50:00Z", "2026-11-01T00:00:00Z"),
      session("2", "2026-11-01T10:00:00Z", "2026-11-01T10:30:00Z"),
      session("3", "2026-11-02T23:00:00Z", "2026-11-03T00:00:00Z"),
    ];
    const out = bucketSeries(rows, from, from + 2 * day, day);
    expect(out.map((b) => b.sessions)).toEqual([2, 0]);
    expect(out[0]?.minutes).toBeCloseTo(40);
    expect(out[0]?.start).toBe(from);
  });
  it("returns empty buckets for an empty window and nothing for an invalid one", () => {
    expect(bucketSeries([], from, from + 3 * day, day)).toHaveLength(3);
    expect(bucketSeries([], from, from, day)).toEqual([]);
    expect(bucketSeries([], from, from + day, 0)).toEqual([]);
  });
  it("keeps a final partial bucket", () => {
    expect(bucketSeries([], from, from + day * 1.5, day)).toHaveLength(2);
  });
});

describe("durations", () => {
  it("uses nearest-rank percentiles", () => {
    const v = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10];
    expect(percentile(v, 0.5)).toBe(5);
    expect(percentile(v, 0.95)).toBe(10);
    expect(percentile([7], 0.95)).toBe(7);
    expect(percentile([], 0.5)).toBeNull();
  });
  it("summarises session minutes without mutating input", () => {
    const rows = [3, 1, 2].map((m, i) => session(String(i), "2026-11-01T00:00:00Z", "2026-11-01T00:01:00Z", { session_minutes: m }));
    const before = rows.map((r) => r.session_minutes);
    expect(durationStats(rows)).toEqual({ count: 3, p50: 2, p95: 3, mean: 2, max: 3 });
    expect(rows.map((r) => r.session_minutes)).toEqual(before);
    expect(durationStats([])).toEqual({ count: 0, p50: null, p95: null, mean: null, max: null });
  });
});

describe("peakConcurrency", () => {
  it("counts overlapping half-open intervals", () => {
    const rows = [
      session("1", "2026-11-01T00:00:00Z", "2026-11-01T00:10:00Z"),
      session("2", "2026-11-01T00:05:00Z", "2026-11-01T00:15:00Z"),
      session("3", "2026-11-01T00:10:00Z", "2026-11-01T00:20:00Z"),
    ];
    expect(peakConcurrency(rows)).toBe(2);
    expect(peakConcurrency([])).toBe(0);
  });
});

describe("groupTotals", () => {
  it("groups, sums and sorts by sessions then key", () => {
    const rows = [
      session("1", "2026-11-01T00:00:00Z", "2026-11-01T00:10:00Z", { end_reason: "client_closed" }),
      session("2", "2026-11-01T00:00:00Z", "2026-11-01T00:05:00Z", { end_reason: "max_duration" }),
      session("3", "2026-11-01T00:00:00Z", "2026-11-01T00:05:00Z", { end_reason: "client_closed" }),
    ];
    expect(groupTotals(rows, (r) => r.end_reason)).toEqual([
      { key: "client_closed", sessions: 2, minutes: 15, share: 2 / 3 },
      { key: "max_duration", sessions: 1, minutes: 5, share: 1 / 3 },
    ]);
  });
});

describe("unconnectedShare", () => {
  it("is the share of all admissions", () => {
    expect(unconnectedShare(9, 1)).toBeCloseTo(0.1);
    expect(unconnectedShare(0, 0)).toBeNull();
  });
});
