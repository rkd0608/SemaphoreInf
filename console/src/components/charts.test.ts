import { describe, expect, it } from "vitest";
import { foldParts, niceMax, type Part } from "./charts";

const part = (key: string, value: number): Part => ({ key, label: key, value, share: value / 10, detail: "" });

describe("niceMax", () => {
  it.each([
    [0, 1],
    [1, 1],
    [3, 5],
    [7, 10],
    [42, 50],
    [180, 200],
    [0.3, 0.5],
  ])("%d -> %d", (value, want) => expect(niceMax(value)).toBe(want));
});

describe("foldParts", () => {
  it("keeps up to four parts", () => {
    expect(foldParts([part("a", 4), part("b", 3)])).toHaveLength(2);
  });
  it("folds the tail into Other without losing value", () => {
    const out = foldParts([part("a", 4), part("b", 2), part("c", 2), part("d", 1), part("e", 1)]);
    expect(out.map((p) => p.key)).toEqual(["a", "b", "c", "__other"]);
    expect(out[3]).toMatchObject({ value: 2, label: "Other (2)" });
    expect(out.reduce((a, p) => a + p.share, 0)).toBeCloseTo(1);
  });
});
