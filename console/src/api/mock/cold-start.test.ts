import { describe, expect, it } from "vitest";
import * as s from "../schemas";
import { createDemoState } from "./data";
import { createDemoTransport } from "./transport";

describe("demo cold start routes", () => {
  const state = createDemoState(Date.parse("2026-11-20T12:00:00Z"));
  const fetchDemo = createDemoTransport(state);
  const org = state.orgs[0]!.id;
  const app = state.apps[org]![0]!.app;

  it("serves ordered launch steps with counts and medians", async () => {
    for (const window of ["24h", "7d"]) {
      const res = await fetchDemo(`/v1/orgs/${org}/cold-start?app=${app}&window=${window}`);
      expect(res.status).toBe(200);
      const start = s.consoleColdStart.parse(((await res.json()) as { data: unknown }).data);
      expect(start.window).toBe(window);
      expect(start.launches).toBeGreaterThan(0);
      expect(start.steps.map((x) => x.name)).toEqual([
        "running", "challenge_issued", "credential_redeemed", "agent_joined",
        "artifact_grants_issued", "artifact_verified", "replica_claimed", "admittable",
      ]);
      for (const step of start.steps) {
        expect(step.count).toBe(start.launches);
        expect(step.p95_seconds).toBeGreaterThanOrEqual(step.p50_seconds);
      }
      expect(start.admittable_p50_seconds).toBeGreaterThan(0);
    }
  });

  it("refuses an unknown window and carries the launch on worker detail", async () => {
    expect((await fetchDemo(`/v1/orgs/${org}/cold-start?window=2h`)).status).toBe(400);
    const list = s.workerList.parse(((await (await fetchDemo(`/v1/orgs/${org}/workers?app=${app}`)).json()) as { data: unknown }).data);
    const worker = list.workers.find((w) => w.phase !== "starting");
    expect(worker?.launch?.milestones.length).toBe(8);
    const detail = await fetchDemo(`/v1/orgs/${org}/workers/${worker!.id}`);
    const one = s.consoleWorker.parse(((await detail.json()) as { data: unknown }).data);
    expect(one.launch?.milestones.at(-1)?.name).toBe("admittable");
  });
});
