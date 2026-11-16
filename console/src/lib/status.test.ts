import { expect, it } from "vitest";
import { succeeded, toneOf } from "./status";

it("maps known states and falls back to neutral", () => {
  expect(toneOf("serving")).toBe("good");
  expect(toneOf("suspended")).toBe("bad");
  expect(toneOf("draining")).toBe("warn");
  expect(toneOf("something_new")).toBe("neutral");
  expect(toneOf("succeeded")).toBe("good");
  expect(succeeded("succeeded")).toBe(true);
  expect(succeeded("denied")).toBe(false);
});
