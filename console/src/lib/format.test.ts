import { describe, expect, it } from "vitest";
import { formatCost, formatCostRate, formatCount, formatLatency, formatMinutes, formatPercent, formatUtc, relativeTime, shortId, titleCase } from "./format";

describe("format", () => {
  it("formats counts compactly", () => {
    expect(formatCount(0)).toBe("0");
    expect(formatCount(1234)).toBe("1,234");
    expect(formatCount(1_250_000)).toBe("1.25M");
  });
  it("formats minutes as a readable duration", () => {
    expect(formatMinutes(null)).toBe("—");
    expect(formatMinutes(0)).toBe("0s");
    expect(formatMinutes(0.5)).toBe("30s");
    expect(formatMinutes(12.5)).toBe("12m 30s");
    expect(formatMinutes(125)).toBe("2h 5m");
    expect(formatMinutes(3000)).toBe("50h 0m");
  });
  it("formats percentages and missing values", () => {
    expect(formatPercent(0.256)).toBe("26%");
    expect(formatPercent(0.004)).toBe("0.4%");
    expect(formatPercent(null)).toBe("—");
  });
  it("formats cost from integer micro-units (ADR-108)", () => {
    expect(formatCost(0)).toBe("$0.00");
    expect(formatCost(4_500_000)).toBe("$4.50");
    expect(formatCost(123_456_789)).toBe("$123.46");
    expect(formatCost(4_000)).toBe("<$0.01");
    expect(formatCost(null)).toBe("—");
    expect(formatCostRate(42_000)).toBe("$0.04/min");
    expect(formatCostRate(4_000)).toBe("<$0.01/min");
    expect(formatCostRate(undefined)).toBe("—");
  });
  it("formats UTC timestamps explicitly", () => {
    expect(formatUtc("2026-11-15T09:05:07.123Z")).toBe("15 Nov 2026, 09:05:07 UTC");
    expect(formatUtc("nope")).toBe("—");
  });
  it("formats relative time in both directions", () => {
    const now = Date.parse("2026-11-15T12:00:00Z");
    expect(relativeTime("2026-11-15T11:59:50Z", now)).toBe("just now");
    expect(relativeTime("2026-11-15T11:15:00Z", now)).toBe("45m ago");
    expect(relativeTime("2026-11-14T10:00:00Z", now)).toBe("1d ago");
    expect(relativeTime("2026-11-15T15:00:00Z", now)).toBe("in 3h");
    expect(relativeTime(undefined, now)).toBe("—");
  });
  it("shortens opaque ids and titles codes", () => {
    expect(shortId("rev_0123456789abcdef")).toBe("rev_01234567");
    expect(shortId("short")).toBe("short");
    expect(shortId("")).toBe("—");
    expect(titleCase("cleanup_pending")).toBe("Cleanup pending");
  });
  it("formats measured latency in ms, then seconds", () => {
    expect(formatLatency(412.4)).toBe("412 ms");
    expect(formatLatency(999.6)).toBe("1.0 s");
    expect(formatLatency(1440)).toBe("1.4 s");
    expect(formatLatency(12_300)).toBe("12 s");
    expect(formatLatency(undefined)).toBe("—");
    expect(formatLatency(null)).toBe("—");
  });
});
