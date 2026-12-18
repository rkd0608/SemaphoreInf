import { describe, expect, it } from "vitest";
import { rowsOf } from "./ModelParts";

describe("conformance rows", () => {
  it("reads the suite's per-model {declared, verified} report", () => {
    const rows = rowsOf([{ model: "a/b", text_input: { declared: true, verified: "pass" }, tools: { declared: false, verified: "unsupported" } }]);
    expect(rows).toEqual([
      { feature: "text_input", status: "pass", note: "declared true" },
      { feature: "tools", status: "unsupported", note: "declared false" },
    ]);
  });
  it("still reads {rows: [...]}", () => {
    expect(rowsOf({ rows: [{ feature: "f", status: "pass" }] })?.[0]?.feature).toBe("f");
  });
  it("returns null for nothing usable", () => {
    expect(rowsOf([{ model: "a/b" }])).toBeNull();
    expect(rowsOf(null)).toBeNull();
  });
});
