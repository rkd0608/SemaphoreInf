import { describe, expect, it } from "vitest";
import { faultedGPUs, faultLabel, formatMiB, gpuSetLabel, gpuSetRows, gpuSummary } from "./gpu";

const reading = (util: number, used: number, extra: Record<string, number | string> = {}) => ({ index: 0, name: "NVIDIA H100 80GB HBM3", util_pct: util, mem_used_mib: used, mem_total_mib: 81_920, ...extra });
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
  it("carries the host driver and the newest CUDA it supports", () => {
    const g = gpuSummary({ sampled_at: "2026-11-20T12:00:00Z", gpus: [{ ...reading(1, 1), driver_version: "570.86.15", cuda_version: "12.8" }], history: [] }, now);
    expect(g).toMatchObject({ cuda: "12.8", driver: "570.86.15" });
    expect(gpuSummary({ sampled_at: "2026-11-20T12:00:00Z", gpus: [reading(1, 1)], history: [] }, now)?.cuda).toBeUndefined();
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

// Plan 38 M7: a worker's GPU set with each device's health, joined to its reading by UUID.
describe("gpu set", () => {
  const a = "GPU-00000000-1234-1234-1234-123456789abc";
  const b = "GPU-00000001-1234-1234-1234-123456789abc";
  const sample = { sampled_at: "2026-11-20T12:00:00Z", gpus: [{ ...reading(70, 10), uuid: b, index: 1 }, { ...reading(30, 5), uuid: a }], history: [] };
  it("lists each held GPU with its health and its reading", () => {
    const rows = gpuSetRows(sample, [
      { uuid: a, health: "healthy" },
      { uuid: b, health: "quarantined", reason: "xid_79", changed_at: "2026-11-20T11:59:00Z" },
    ]);
    expect(rows.map((r) => [r.uuid, r.health, r.reading?.util_pct])).toEqual([
      [a, "healthy", 30],
      [b, "out_of_service", 70],
    ]);
    expect(rows[1]?.fault).toBe("Fatal GPU error (Xid 79)");
  });
  it("falls back to readings, in device order, with health unknown rather than healthy", () => {
    const rows = gpuSetRows(sample, undefined);
    expect(rows.map((r) => [r.uuid, r.health])).toEqual([
      [a, "unknown"],
      [b, "unknown"],
    ]);
    expect(gpuSetRows(sample, []).every((r) => r.health === "unknown")).toBe(true);
    expect(gpuSetRows(undefined, undefined)).toEqual([]);
  });
  it("keeps a held GPU with no reading, as a lost GPU has none", () => {
    const rows = gpuSetRows({ ...sample, gpus: [] }, [{ uuid: a, health: "quarantined", reason: "lost" }]);
    expect(rows).toHaveLength(1);
    expect(rows[0]?.reading).toBeUndefined();
    expect(rows[0]?.fault).toBe("GPU lost from the host");
  });
  it("says when an operator is returning a GPU to service; it is still out of service", () => {
    const rows = gpuSetRows({ ...sample, gpus: [] }, [{ uuid: a, health: "clearing", reason: "xid_79" }]);
    expect(rows[0]?.health).toBe("out_of_service");
    expect(rows[0]?.fault).toBe("Fatal GPU error (Xid 79) · being returned to service");
  });
  it("orders held GPUs by device index, a GPU with no reading last", () => {
    const c = "GPU-00000002-1234-1234-1234-123456789abc";
    const rows = gpuSetRows(sample, [
      { uuid: c, health: "quarantined", reason: "lost" },
      { uuid: b, health: "healthy" },
      { uuid: a, health: "healthy" },
    ]);
    expect(rows.map((r) => r.uuid)).toEqual([a, b, c]);
  });
  it("names every fault reason the host reports", () => {
    expect(faultLabel("ecc_uncorrected")).toBe("Uncorrected memory error");
    expect(faultLabel("row_remap_failure")).toBe("Memory row remap failed");
    expect(faultLabel("row_remap_pending")).toBe("Memory row remap pending");
    expect(faultLabel("retired_pages_pending")).toBe("Retired memory pages pending");
    expect(faultLabel("nvlink_down")).toBe("NVLink down");
    expect(faultLabel("something_new")).toBe("something new");
  });
  it("counts faulted GPUs and names the per-replica set", () => {
    expect(faultedGPUs([{ uuid: a, health: "healthy" }, { uuid: b, health: "quarantined" }])).toBe(1);
    expect(faultedGPUs(undefined)).toBe(0);
    expect(gpuSetLabel({ type: "H100", count: 4 })).toBe("4 × H100");
    expect(gpuSetLabel({ type: "L40S", count: 1 })).toBe("1 × L40S");
    expect(gpuSetLabel({ type: "", count: 0 })).toBe("CPU only");
    expect(gpuSetLabel(undefined)).toBeNull();
  });
});
