import { describe, expect, it } from "vitest";
import { allowProxied } from "./proxyGuard";

const req = (headers: Record<string, string>) => ({ host: "127.0.0.1:5173", ...headers });

describe("allowProxied", () => {
  it("allows the console's own requests", () => {
    expect(allowProxied(req({ "sec-fetch-site": "same-origin", origin: "http://127.0.0.1:5173" }))).toBe(true);
    expect(allowProxied(req({ "sec-fetch-site": "same-origin" }))).toBe(true);
  });
  it("allows non-browser clients that send no fetch metadata", () => {
    expect(allowProxied(req({}))).toBe(true);
  });
  it.each([
    ["a cross-site page", { "sec-fetch-site": "cross-site", origin: "https://evil.example" }],
    ["a same-site but different-origin page", { "sec-fetch-site": "same-site", origin: "http://127.0.0.1:9999" }],
    ["a mismatched Origin without fetch metadata", { origin: "https://evil.example" }],
    ["an opaque origin", { origin: "null" }],
    ["a top-level navigation", { "sec-fetch-site": "none" }],
    ["a rebinding host", { host: "evil.example:5173", "sec-fetch-site": "same-origin" }],
  ])("refuses %s", (_name, headers) => {
    expect(allowProxied(req(headers))).toBe(false);
  });
  it("accepts localhost names for the dev server host", () => {
    expect(allowProxied({ host: "localhost:5173", origin: "http://localhost:5173", "sec-fetch-site": "same-origin" })).toBe(true);
    expect(allowProxied({ host: "[::1]:5173" })).toBe(true);
  });
});
