import { describe, expect, it } from "vitest";
import { consoleHref, isMarketingHost, landingHref } from "./hosts";

describe("hosts", () => {
  it("recognises only the marketing hosts", () => {
    expect(isMarketingHost("semafore.app")).toBe(true);
    expect(isMarketingHost("WWW.semafore.app")).toBe(true);
    expect(isMarketingHost("console.semafore.app")).toBe(false);
    expect(isMarketingHost("localhost")).toBe(false);
  });

  it("sends console paths to the console host from the landing page", () => {
    expect(consoleHref("/signup", "semafore.app")).toBe("https://console.semafore.app/signup");
    expect(consoleHref("/login?return=%2F", "www.semafore.app")).toBe("https://console.semafore.app/login?return=%2F");
    expect(consoleHref("/signup", "console.semafore.app")).toBe("/signup");
    expect(consoleHref("/", "localhost")).toBe("/");
  });

  it("refuses anything but a path", () => {
    expect(() => consoleHref("https://evil.test/", "semafore.app")).toThrow();
    expect(() => consoleHref("//evil.test/", "semafore.app")).toThrow();
  });

  it("links to the landing page on semafore.app, except on a local console", () => {
    expect(landingHref("console.semafore.app")).toBe("https://semafore.app/");
    expect(landingHref("console.staging.example.test")).toBe("https://semafore.app/");
    expect(landingHref("localhost")).toBe("/welcome");
    expect(landingHref("127.0.0.1")).toBe("/welcome");
  });
});
