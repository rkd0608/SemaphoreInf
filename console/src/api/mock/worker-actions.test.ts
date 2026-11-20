import { describe, expect, it } from "vitest";
import * as s from "../schemas";
import { createDemoState } from "./data";
import { createDemoTransport } from "./transport";

describe("demo worker drain and replace (P22-C1)", () => {
  const state = createDemoState(Date.parse("2026-11-20T12:00:00Z"));
  const fetchDemo = createDemoTransport(state);
  const org = state.orgs[0]!.id;
  const app = state.apps[org]![0]!.app;

  it("drains a worker and records a pending replacement", async () => {
    const list = s.workerList.parse(((await (await fetchDemo(`/v1/orgs/${org}/workers?app=${app}`)).json()) as { data: unknown }).data);
    const worker = list.workers[0]!;
    const drain = await fetchDemo(`/v1/orgs/${org}/workers/${worker.id}/drain?app=${app}`, { method: "POST" });
    expect(drain.status).toBe(200);
    expect(s.workerDrainReceipt.parse(((await drain.json()) as { data: unknown }).data).allocation_id).toBe(worker.id);
    const after = s.workerList.parse(((await (await fetchDemo(`/v1/orgs/${org}/workers?app=${app}`)).json()) as { data: unknown }).data);
    expect(after.workers.find((w) => w.id === worker.id)?.phase).toBe("draining");

    // A record without a replacement is absent, not an invented one.
    const missing = await fetchDemo(`/v1/orgs/${org}/workers/${worker.id}/replacement`);
    expect(((await missing.json()) as { ok: boolean }).ok).toBe(false);

    const replace = await fetchDemo(`/v1/orgs/${org}/workers/${worker.id}/replace?app=${app}`, { method: "POST" });
    const first = s.workerReplacement.parse(((await replace.json()) as { data: unknown }).data);
    expect(first.state).toBe("pending");
    // Repeating the request returns the pending row.
    const again = s.workerReplacement.parse(
      ((await (await fetchDemo(`/v1/orgs/${org}/workers/${worker.id}/replace?app=${app}`, { method: "POST" })).json()) as { data: unknown }).data,
    );
    expect(again.replacement_id).toBe(first.replacement_id);
    const read = s.workerReplacement.parse(((await (await fetchDemo(`/v1/orgs/${org}/workers/${worker.id}/replacement`)).json()) as { data: unknown }).data);
    expect(read.worker_id).toBe(worker.id);
  });
});
