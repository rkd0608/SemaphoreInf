import { describe, expect, it } from "vitest";
import * as s from "./schemas";

describe("schemas", () => {
  it("treats a null list as empty (Go nil slices)", () => {
    expect(s.organizations.parse(null)).toEqual([]);
    expect(s.appPage.parse({ apps: null })).toEqual({ apps: [] });
    expect(s.diagnostics.parse({ app: "a", output_retention_hours: 0, events: null, failures: null }).events).toEqual([]);
  });
  it("ignores unknown fields and rejects a wrong type", () => {
    const org = { id: "org_1", name: "Acme", role: "owner", state: "active", extra: true };
    expect(s.organization.parse(org)).toEqual({ id: "org_1", name: "Acme", role: "owner", state: "active" });
    expect(s.organization.safeParse({ ...org, id: 7 }).success).toBe(false);
  });
  it("accepts a key with and without its one-time token", () => {
    const key = { id: "key_1", name: "ci", scopes: ["apps:read"], expires_at: "2026-12-01T00:00:00Z" };
    expect(s.serviceKey.parse(key).token).toBeUndefined();
    expect(s.serviceKey.parse({ ...key, token: "svc_x", revoked_at: null }).token).toBe("svc_x");
  });
  it("parses the demo fixtures used by the mock transport", async () => {
    const { createDemoState } = await import("./mock/data");
    const state = createDemoState(Date.parse("2026-11-15T12:00:00Z"));
    expect(s.organizations.parse(state.orgs).length).toBeGreaterThan(0);
    const org = state.orgs[0]!.id;
    expect(s.appPage.parse({ apps: state.apps[org] }).apps.length).toBeGreaterThan(2);
    expect(s.auditEvents.parse(state.audit[org]).length).toBeGreaterThan(0);
    expect(s.serviceKeys.parse(state.keys[org]).length).toBeGreaterThan(0);
    for (const row of state.sessions[org]!.slice(0, 50)) s.usageSession.parse(row);
  });
});

describe("cost (ADR-108)", () => {
  it("reads attributed cost, groups and a budget", () => {
    const totals = {
      workers: 3, worker_seconds: 10800, gpu_seconds: 10800,
      billed_micros: 12_600_000, session_micros: 4_200_000, idle_micros: 8_400_000,
      session_minutes: 70, micros_per_session_minute: 180_000, session_micros_per_minute: 60_000,
    };
    const cost = s.consoleCost.parse({
      from: "2026-11-20T00:00:00Z", to: "2026-11-21T00:00:00Z", window: "24h",
      totals, groups: [{ app: "voice", revision: "rev_1", ...totals }],
      budget: { period: "2026-11", limit_micros: 50_000_000, alert_percent: 80, spent_micros: 12_600_000, percent: 25.2 },
    });
    expect(cost.groups[0]?.app).toBe("voice");
    expect(cost.budget?.alert_percent).toBe(80);
    expect(cost.totals.session_micros + cost.totals.idle_micros).toBe(cost.totals.billed_micros);
  });
  it("leaves a budget and rates absent rather than inventing zero", () => {
    const cost = s.consoleCost.parse({
      from: "2026-11-20T00:00:00Z", to: "2026-11-21T00:00:00Z", window: "7d",
      totals: { workers: 0, worker_seconds: 0, gpu_seconds: 0, billed_micros: 0, session_micros: 0, idle_micros: 0, session_minutes: 0 },
      groups: null, budget: null,
    });
    expect(cost.groups).toEqual([]);
    expect(cost.budget ?? null).toBeNull();
    expect(cost.totals.micros_per_session_minute).toBeUndefined();
  });
});

describe("gateway measurements (ADR-107)", () => {
  it("reads summary latency, and an older server without it", () => {
    const base = { sessions: { waiting: 0, connected: 1 }, workers: {}, apps_serving: 1, at: "2026-11-20T12:00:00Z" };
    expect(s.consoleSummary.parse({ ...base, latency: { first_output_p50_ms: 310, first_output_p95_ms: 820, reply_p50_ms: 400, sessions: 12 } }).latency.first_output_p50_ms).toBe(310);
    expect(s.consoleSummary.parse(base).latency).toEqual({ sessions: 0 });
  });
  it("reads a session's timing and leaves it absent when unmeasured", () => {
    const base = { id: "s1", app: "voice", state: "ended", admitted_at: "2026-11-20T12:00:00Z", moved: false };
    const timed = s.consoleSession.parse({ ...base, timing: { first_output_ms: 280, replies: 3, reply_ms: [300, 410, 520], max_stall_ms: 1200 } });
    expect(timed.timing?.reply_ms).toEqual([300, 410, 520]);
    expect(s.consoleSession.parse(base).timing).toBeUndefined();
  });
  it("reads series medians with nulls for buckets nobody measured", () => {
    const parsed = s.series.parse({ window: "1h", step_seconds: 60, buckets: ["2026-11-20T12:00:00Z"], counts: {}, latency: { first_output_p50_ms: [null], reply_p50_ms: [410] } });
    expect(parsed.latency.first_output_p50_ms).toEqual([null]);
    expect(s.series.parse({ window: "1h", step_seconds: 60, buckets: [], counts: {} }).latency).toEqual({});
  });
});

