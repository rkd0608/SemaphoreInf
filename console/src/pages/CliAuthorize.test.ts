import { describe, expect, it } from "vitest";
import { normalize } from "./CliAuthorize";

describe("CLI sign-in code", () => {
  it("accepts the code as typed or shown", () => {
    expect(normalize("hjkd-qwpt")).toBe("HJKD-QWPT");
    expect(normalize(" HJKD QWPT ")).toBe("HJKD-QWPT");
    expect(normalize("HJKDQWPT")).toBe("HJKD-QWPT");
  });
  it("leaves an incomplete code for the form to ask again", () => {
    expect(normalize("HJK")).toBe("HJK");
    expect(normalize("")).toBe("");
  });
});
