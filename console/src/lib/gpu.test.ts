import { describe, expect, it } from "vitest";
import { formatMiB, gpuSummary } from "./gpu";

const reading = (util: number, used: number, extra: Record<string, number> = {}) => ({ index: 0, name: "NVIDIA H100 80GB HBM3", util_pct: util, mem_used_mib: used, mem_total_mib: 81_920, ...extra });
const now = Date.parse("2026-11-20T12:00:00Z");

describe("gpu summary", () => {
  it("is absent for a worker that never reported", () => {
    expect(gpuSummary(undefined, now)).toBeNull();
  });
  it("averages use and adds memory across devices, naming the model once", () => {
    const g = gpuSummary({ sampled_at: "2026-11-20T11:59:55Z", gpus: [reading(80, 40_960), { ...reading(20, 20_480), index: 1 }], history: [] }, now);
    expect(g).toMatchObject({ util: 0.5, memUsed: 61_440, memTotal: 163_840, devices: "2 × NVIDIA H100 80GB HBM3", stale: false });
  });
  it("marks a reading older than a minute as stale", () => {
    expect(gpuSummary({ sampled_at: "2026-11-20T11:58:30Z", gpus: [reading(10, 1)], history: [] }, now)?.stale).toBe(true);
  });
  it("names mixed devices plainly", () => {
    const g = gpuSummary({ sampled_at: "2026-11-20T12:00:00Z", gpus: [reading(1, 1), { ...reading(1, 1), index: 1, name: "NVIDIA L4" }], history: [] }, now);
    expect(g?.devices).toBe("2 GPUs");
  });
});

describe("memory", () => {
  it("shows GiB above a gibibyte", () => {
    expect(formatMiB(512)).toBe("512 MiB");
    expect(formatMiB(61_234)).toBe("59.8 GiB");
    expect(formatMiB(81_920)).toBe("80 GiB");
    expect(formatMiB(163_118)).toBe("159 GiB");
  });
});
