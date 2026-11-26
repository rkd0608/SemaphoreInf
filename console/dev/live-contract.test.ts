// Contract check against a running organization API. Skipped unless the environment names one:
//   SEMA_LIVE_API_URL    loopback API base URL
//   SEMA_LIVE_TOKEN      credential of an owner or admin of SEMA_LIVE_ORG
//   SEMA_LIVE_ORG        organization ID
//   SEMA_LIVE_APP        an app in that organization
//   SEMA_LIVE_VIEWER_TOKEN, SEMA_LIVE_OUTSIDER_TOKEN   optional: role and isolation checks
//   SEMA_LIVE_AUTH_KIND  service-key for the staging harness's scoped key contract
// It uses the console's own client, paths and schemas, so a passing run means the console can
// read what this API version returns.
import { describe, expect, it } from "vitest";
import type { z } from "zod";
import { ApiError, createClient, seg, type Client } from "../src/api/client";
import * as s from "../src/api/schemas";
import { fetchUsageReport } from "../src/api/usage";
import { usageWindow } from "../src/lib/time";

const env = process.env;
const url = env.SEMA_LIVE_API_URL ?? "";
const org = env.SEMA_LIVE_ORG ?? "";
const app = env.SEMA_LIVE_APP ?? "";
const ready = url !== "" && org !== "" && app !== "" && (env.SEMA_LIVE_TOKEN ?? "") !== "";
const serviceKey = env.SEMA_LIVE_AUTH_KIND === "service-key";

const clientFor = (token: string): Client =>
  createClient((path, init) => {
    const headers = new Headers(init?.headers);
    headers.set("Authorization", `Bearer ${token}`);
    return fetch(url + path, { ...init, headers, credentials: undefined, cache: undefined });
  });

const base = `/v1/orgs/${seg(org)}`;
const appBase = `${base}/apps/${seg(app)}`;
const kindOf = (p: Promise<unknown>): Promise<string> => p.then(() => "ok", (e: unknown) => (e instanceof ApiError ? e.kind : "threw"));

describe.skipIf(!ready)("live organization API", () => {
  const owner = clientFor(env.SEMA_LIVE_TOKEN ?? "");
  const humanReads: [string, string, z.ZodType][] = [
    ["organizations", "/v1/orgs", s.organizations],
    ["members", `${base}/members`, s.members],
    ["invitations", `${base}/invitations`, s.invitationPage],
    ["keys", `${base}/keys`, s.serviceKeys],
    ["audit", `${base}/audit`, s.auditEvents],
    ["archive status", `${base}/archive`, s.archiveStatus],
  ];
  const reads: [string, string, z.ZodType][] = [
    ["apps", `${base}/apps`, s.appPage],
    ["app", appBase, s.appDetail],
    ["deployments", `${appBase}/deployments`, s.deployments],
    ["logs", `${appBase}/logs`, s.replicaLogs],
    ["diagnostics", `${appBase}/diagnostics`, s.diagnostics],
    ["app output", `${appBase}/app-output`, s.appOutput],
    // Console reads (ADR-102). Series answers 503 when ClickHouse is not configured.
    ["summary", `${base}/summary`, s.consoleSummary],
    ["app summary", `${base}/summary?app=${seg(app)}`, s.consoleSummary],
    ["live sessions", `${base}/sessions?app=${seg(app)}&state=live`, s.sessionPage],
    ["ended sessions", `${base}/sessions?app=${seg(app)}&state=ended`, s.sessionPage],
    ["workers", `${base}/workers?app=${seg(app)}`, s.workerList],
    ["activity", `${base}/activity`, s.activityPage],
  ];
  it.each(serviceKey ? reads : [...humanReads, ...reads])("reads %s", async (_name, path, schema) => {
    await expect(owner.get(path, schema)).resolves.toBeDefined();
  });
  if (serviceKey) {
    it.each(humanReads)("refuses human-only %s", async (_name, path) => {
      expect(await kindOf(owner.get(path, s.nothing))).toBe("forbidden");
    });
  }

  it.each(["24h", "7d", "30d"] as const)("reads the %s usage window", async (range) => {
    const report = await fetchUsageReport(owner, org, usageWindow(range, Date.now()));
    expect(report.sessions.length).toBe(report.session_count);
  });

  it("downloads the usage CSV with the documented header", async () => {
    const w = usageWindow("7d", Date.now());
    const blob = await owner.download(`${base}/usage/report.csv?from=${seg(new Date(w.from).toISOString())}&to=${seg(new Date(w.to).toISOString())}`);
    expect((await blob.text()).split("\n")[0]).toContain("record_type,session_id,app");
  });

  it("follows the live event stream and gets a cursor back", async () => {
    const controller = new AbortController();
    const ids: string[] = [];
    const done = owner.stream(`${base}/events/stream?since=3600`, (m) => {
      if (m.id) ids.push(m.id);
      if (ids.length > 0) controller.abort();
    }, { signal: controller.signal });
    setTimeout(() => controller.abort(), 20_000);
    await done.catch((e: unknown) => {
      if (!(e instanceof DOMException && e.name === "AbortError")) throw e;
    });
    expect(ids.length).toBeGreaterThan(0);
  }, 25_000);

  it.skipIf(serviceKey)("lists the organization with a role the console knows", async () => {
    const mine = (await owner.get("/v1/orgs", s.organizations)).find((o) => o.id === org);
    expect(["owner", "admin", "developer", "viewer"]).toContain(mine?.role);
  });

  it.skipIf(!env.SEMA_LIVE_VIEWER_TOKEN)("gives a viewer app reads and refuses admin reads and writes", async () => {
    const viewer = clientFor(env.SEMA_LIVE_VIEWER_TOKEN ?? "");
    expect(await kindOf(viewer.get(`${base}/apps`, s.appPage))).toBe("ok");
    expect(await kindOf(viewer.get(appBase, s.appDetail))).toBe("ok");
    for (const path of ["members", "keys", "audit", "invitations"]) {
      expect(await kindOf(viewer.get(`${base}/${path}`, s.nothing)), path).toBe("forbidden");
    }
    expect(await kindOf(viewer.send("POST", `${appBase}/pause`, s.nothing))).toBe("forbidden");
    expect(await kindOf(viewer.send("PATCH", base, s.nothing, { body: { name: "x" } }))).toBe("forbidden");
  });

  it.skipIf(!env.SEMA_LIVE_OUTSIDER_TOKEN)("shows a member of another organization nothing", async () => {
    const outsider = clientFor(env.SEMA_LIVE_OUTSIDER_TOKEN ?? "");
    if (serviceKey) {
      expect(await kindOf(outsider.get("/v1/orgs", s.nothing))).toBe("forbidden");
    } else {
      const theirs = await outsider.get("/v1/orgs", s.organizations);
      expect(theirs.some((o) => o.id === org)).toBe(false);
    }
    const paths = [`${base}/apps`, appBase, `${appBase}/logs`, `${appBase}/diagnostics`, `${appBase}/deployments`, `${base}/members`, `${base}/keys`, `${base}/audit`, `${base}/usage`, `${base}/archive`];
    for (const path of paths) {
      expect(["forbidden", "not_found"], path).toContain(await kindOf(outsider.get(path, s.nothing)));
    }
    const w = usageWindow("7d", Date.now());
    expect(["forbidden", "not_found"]).toContain(await kindOf(fetchUsageReport(outsider, org, w)));
    expect(["forbidden", "not_found"]).toContain(await kindOf(outsider.send("POST", `${appBase}/suspend`, s.nothing)));
  });
});
