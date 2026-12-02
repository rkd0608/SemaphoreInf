import { describe, expect, it } from "vitest";
import { buttonProviders, estimateMonthlyCost, loginHref, orgNameProblem, safeReturn } from "./marketing";

describe("estimateMonthlyCost", () => {
  it("multiplies minutes by the per-minute rate and splits dollars and cents", () => {
    expect(estimateMonthlyCost(40_000, 0.028)).toEqual({ dollars: "1,120", cents: "00" });
    expect(estimateMonthlyCost(1_500, 0.002)).toEqual({ dollars: "3", cents: "00" });
    expect(estimateMonthlyCost(1_234, 0.0283)).toEqual({ dollars: "34", cents: "92" });
  });
  it("never shows negative or non-finite amounts", () => {
    expect(estimateMonthlyCost(-5, 0.03)).toEqual({ dollars: "0", cents: "00" });
    expect(estimateMonthlyCost(Number.NaN, 0.03)).toEqual({ dollars: "0", cents: "00" });
  });
  it("carries rounding into the dollars", () => {
    expect(estimateMonthlyCost(1, 9.999)).toEqual({ dollars: "10", cents: "00" });
  });
});

describe("safeReturn", () => {
  it("keeps same-origin console paths", () => {
    expect(safeReturn("/org_1/apps?x=1")).toBe("/org_1/apps?x=1");
    expect(safeReturn("/cli/authorize?code=ABCD-EFGH")).toBe("/cli/authorize?code=ABCD-EFGH");
  });
  it("refuses other origins, the API and the auth pages themselves", () => {
    for (const bad of [null, "", "org", "//evil.example/x", "/\\evil", "https://evil.example", "/v1/orgs", "/login", "/signup?x=1", "/welcome"]) {
      expect(safeReturn(bad)).toBe("/");
    }
  });
});

describe("loginHref", () => {
  it("sends the person to hosted sign-in with an encoded return path", () => {
    expect(loginHref("/org_1/apps")).toBe("/v1/auth/login?return=%2Forg_1%2Fapps");
    expect(loginHref("//evil.example")).toBe("/v1/auth/login?return=%2F");
  });
  it("adds the provider, sign-up intent and email hint the API understands", () => {
    expect(loginHref("/", { provider: "github" })).toBe("/v1/auth/login?return=%2F&provider=github");
    expect(loginHref("/", { provider: "google", signup: true })).toBe("/v1/auth/login?return=%2F&provider=google&intent=signup");
    expect(loginHref("/x", { provider: "email", email: " ada@example.test " })).toBe("/v1/auth/login?return=%2Fx&provider=email&login_hint=ada%40example.test");
  });
  it("sends an email hint only with the email provider", () => {
    expect(loginHref("/", { provider: "github", email: "a@b.test" })).toBe("/v1/auth/login?return=%2F&provider=github");
  });
});

describe("buttonProviders", () => {
  it("orders known providers and leaves email to its own form", () => {
    expect(buttonProviders(["email", "sso", "github", "google"])).toEqual(["google", "github", "sso"]);
    expect(buttonProviders(["okta-workforce", "github"])).toEqual(["github", "okta-workforce"]);
    expect(buttonProviders([])).toEqual([]);
  });
});

describe("orgNameProblem", () => {
  it("accepts names the API accepts", () => {
    expect(orgNameProblem("Northwind Voice")).toBeNull();
    expect(orgNameProblem("  padded  ")).toBeNull();
    expect(orgNameProblem("x".repeat(80))).toBeNull();
  });
  it("explains what to fix otherwise", () => {
    expect(orgNameProblem("   ")).toMatch(/Enter a name/);
    expect(orgNameProblem("x".repeat(81))).toMatch(/80 characters/);
    expect(orgNameProblem("bad\u0007name")).toMatch(/control characters/);
  });
});
