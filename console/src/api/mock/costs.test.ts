import { describe, expect, it } from "vitest";
import * as s from "../schemas";
import { createDemoState } from "./data";
import { createDemoTransport } from "./transport";

// The demo transport must serve the Usage and cost page exactly like the API (ADR-108), so a
// direct reload in demo mode never shows a different shape than a live stack.
describe("demo cost routes", () => {
  const state = createDemoState(Date.parse("2026-11-20T12:00:00Z"));
  const fetchDemo = createDemoTransport(state);
  const org = state.orgs[0]!.id;
  const read = async (path: string) => {
    const res = await fetchDemo(`/v1/orgs/${org}${path}`);
    return { status: res.status, body: (await res.json()) as { ok: boolean; data: unknown; error?: string } };
  };

  it("serves attributed cost whose session and idle parts add up", async () => {
    for (const window of ["24h", "7d", "30d"]) {
      const { status, body } = await read(`/costs?window=${window}`);
      expect(status).toBe(200);
      const cost = s.consoleCost.parse(body.data);
      expect(cost.window).toBe(window);
      expect(cost.totals.session_micros + cost.totals.idle_micros).toBe(cost.totals.billed_micros);
      expect(cost.groups.length).toBeGreaterThan(0);
      for (const g of cost.groups) expect(g.session_micros + g.idle_micros).toBe(g.billed_micros);
    }
  });

  it("refuses an unknown window and serves the budget write", async () => {
    expect((await read("/costs?window=2h")).status).toBe(400);
    const saved = await fetchDemo(`/v1/orgs/${org}/costs/budget`, {
      method: "PUT",
      body: JSON.stringify({ limit_micros: 50_000_000, alert_percent: 80 }),
    });
    expect(saved.status).toBe(200);
    const budget = s.costBudget.parse(((await saved.json()) as { data: unknown }).data);
    expect(budget.limit_micros).toBe(50_000_000);
    expect(budget.alert_percent).toBe(80);
    const readBack = s.costBudget.parse((await read("/costs/budget")).body.data);
    expect(readBack.limit_micros).toBe(50_000_000);
  });
});
