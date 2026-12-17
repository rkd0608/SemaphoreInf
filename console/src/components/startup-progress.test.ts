import { describe, expect, it } from "vitest";
import { startupSteps } from "./startup-progress";

const rev = "rev_a";
const base = { revisions: [], replicas: [], allocations: [] };

describe("startupSteps", () => {
  it("shows the weight download with a meter while a machine fetches weights", () => {
    const steps = startupSteps(
      { ...base, allocations: [{ allocation_id: "a1", revision_id: rev, phase: "running", weights: { downloaded_bytes: 9.2e9, total_bytes: 17.5e9, updated_at: "t" } }] },
      rev,
    );
    expect(steps).toEqual([{ key: "alloc-a1", label: "Downloading weights", detail: "9.2 of 17.5 GB", ratio: 9.2e9 / 17.5e9 }]);
  });

  it("names each stage from preparation to the replica", () => {
    const steps = startupSteps(
      {
        revisions: [{ revision_id: rev, preparation: "preparing", preparation_failure: "" }],
        allocations: [
          { allocation_id: "a1", revision_id: rev, phase: "booting" },
          { allocation_id: "a2", revision_id: rev, phase: "running", weights: { downloaded_bytes: 5, total_bytes: 5, updated_at: "t" } },
          { allocation_id: "a3", revision_id: "other", phase: "booting" },
        ],
        replicas: [{ replica_id: "r1", revision_id: rev, phase: "starting", startup_phase: "health_check" }],
      },
      rev,
    );
    expect(steps.map((s) => [s.label, s.detail])).toEqual([
      ["Preparing weights", undefined],
      ["Machine booting", undefined],
      ["Replica starting", "health check"],
    ]);
  });

  it("says the machine is joining before it reports any download", () => {
    const steps = startupSteps({ ...base, allocations: [{ allocation_id: "a1", revision_id: rev, phase: "running" }] }, rev);
    expect(steps[0]?.label).toBe("Machine starting");
  });
});
