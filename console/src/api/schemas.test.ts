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
