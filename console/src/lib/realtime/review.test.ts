// Regression tests for the R5 review fixes: resampling for the WebSocket input, the Python
// snippet's preset, and prototype-free control values.
import { describe, expect, it } from "vitest";
import { controlSchema } from "../../api/realtimeSchemas";
import { initialValues } from "./controls";
import { pyString, realtimeSnippet } from "./snippets";
import { resample } from "./transport";

describe("resample", () => {
  it("returns the input when the rates match", () => {
    const x = new Float32Array([0.1, 0.2]);
    expect(resample(x, 24_000, 24_000)).toBe(x);
  });

  it("halves 48 kHz to 24 kHz and interpolates", () => {
    const out = resample(new Float32Array([0, 0.5, 1, 0.5]), 48_000, 24_000);
    expect(Array.from(out)).toEqual([0, 1]);
    const up = resample(new Float32Array([0, 1]), 12_000, 24_000);
    expect(up.length).toBe(4);
    expect(up[1]).toBeCloseTo(0.5);
  });
});

describe("python snippet", () => {
  it("parses the preset as JSON, so true, false and null are valid Python", () => {
    const code = realtimeSnippet("python", { model: "qwen/qwen3-omni@2026-12-17", alias: null, preset: { audio: { input: { turn_detection: null } }, flag: true } });
    expect(code).toContain(`json.loads('{"audio":{"input":{"turn_detection":null}},"flag":true}')`);
    expect(code).not.toMatch(/"session": \{/);
  });

  it("escapes quotes and backslashes in Python string literals", () => {
    expect(pyString(`it's a \\ path`)).toBe(`'it\\'s a \\\\ path'`);
  });
});

describe("control values", () => {
  it("keeps an id named __proto__ as an ordinary key", () => {
    const schema = controlSchema.parse({ controls: [{ id: "__proto__", label: "x", path: "session.x", type: "text", default: "v" }] });
    const values = initialValues(schema);
    expect(Object.getPrototypeOf(values)).toBeNull();
    expect(values["__proto__"]).toBe("v");
  });
});
