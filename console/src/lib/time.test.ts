import { describe, expect, it } from "vitest";
import { usageWindow } from "./time";

describe("usageWindow", () => {
  const now = Date.parse("2026-11-15T12:34:56Z");
  it("aligns day presets to UTC days and includes today", () => {
    const w = usageWindow("7d", now);
    expect(new Date(w.to).toISOString()).toBe("2026-11-16T00:00:00.000Z");
    expect(new Date(w.from).toISOString()).toBe("2026-11-09T00:00:00.000Z");
    expect(w.step).toBe(86_400_000);
  });
  it("aligns 24h to hours", () => {
    const w = usageWindow("24h", now);
    expect(new Date(w.to).toISOString()).toBe("2026-11-15T13:00:00.000Z");
    expect(w.to - w.from).toBe(86_400_000);
    expect(w.step).toBe(3_600_000);
  });
  it("keeps 30d within the API's 31 day limit", () => {
    const w = usageWindow("30d", now);
    expect((w.to - w.from) / 86_400_000).toBe(30);
  });
});
