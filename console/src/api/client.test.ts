import { describe, expect, it, vi } from "vitest";
import { z } from "zod";
import { ApiError, createClient, seg, type Transport } from "./client";
import { fetchUsageReport } from "./usage";
import type { UsageReport, UsageSession } from "./schemas";

const json = (status: number, body: unknown, headers: Record<string, string> = {}): Response =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });

describe("seg", () => {
  it("encodes separators and escapes dot segments", () => {
    expect(seg("a/b?c")).toBe("a%2Fb%3Fc");
    expect(seg("..")).toBe("%2E%2E");
    expect(seg(".")).toBe("%2E");
    expect(seg("v1.2")).toBe("v1.2");
  });
});

describe("client", () => {
  it("unwraps the envelope and validates the data", async () => {
    const transport = vi.fn<Transport>(async () => json(200, { ok: true, data: { n: 1 } }));
    const client = createClient(transport);
    await expect(client.get("/v1/orgs", z.object({ n: z.number() }))).resolves.toEqual({ n: 1 });
    const [url, init] = transport.mock.calls[0] ?? [];
    expect(url).toBe("/v1/orgs");
    expect(init?.credentials).toBe("same-origin");
    expect(new Headers(init?.headers).has("Authorization")).toBe(false);
  });

  it("raises the API's message, status and request ID", async () => {
    const client = createClient(async () =>
      json(403, { ok: false, data: null, error: "organization action not permitted" }, { "X-Request-ID": "req_1" }),
    );
    const err = await client.get("/v1/orgs/x", z.unknown()).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 403, kind: "forbidden", message: "organization action not permitted", requestId: "req_1" });
  });

  it("keeps the API's error code for the docs link, ignoring malformed codes", async () => {
    const client = createClient(async () =>
      json(503, { ok: false, data: null, error: "service temporarily unavailable", code: "unavailable" }, { "X-Request-ID": "req_2" }),
    );
    const err = (await client.get("/p", z.unknown()).catch((e: unknown) => e)) as ApiError;
    expect(err).toMatchObject({ code: "unavailable", requestId: "req_2" });
    const odd = createClient(async () => json(500, { ok: false, data: null, error: "x", code: "<script>" }));
    expect(((await odd.get("/p", z.unknown()).catch((e: unknown) => e)) as ApiError).code).toBeUndefined();
  });

  it.each([
    [401, "unauthorized"],
    [404, "not_found"],
    [409, "conflict"],
    [422, "too_large"],
    [500, "server"],
  ])("maps %i to %s", async (status, kind) => {
    const client = createClient(async () => json(status, { ok: false, data: null, error: "x" }));
    await expect(client.get("/p", z.unknown())).rejects.toMatchObject({ kind });
  });

  it("reports a non-JSON body without leaking it", async () => {
    const client = createClient(async () => new Response("<html>secret upstream page</html>", { status: 502 }));
    const err = (await client.get("/p", z.unknown()).catch((e: unknown) => e)) as ApiError;
    expect(err.kind).toBe("server");
    expect(err.message).not.toContain("secret");
  });

  it("rejects a response that does not match the schema", async () => {
    const client = createClient(async () => json(200, { ok: true, data: { n: "one" } }));
    await expect(client.get("/p", z.object({ n: z.number() }))).rejects.toMatchObject({ kind: "invalid_response" });
  });

  it("maps a network failure", async () => {
    const client = createClient(async () => {
      throw new TypeError("fetch failed");
    });
    await expect(client.get("/p", z.unknown())).rejects.toMatchObject({ kind: "network", status: 0 });
  });

  it("sends JSON writes with an idempotency key when asked", async () => {
    const transport = vi.fn<Transport>(async () => json(202, { ok: true, data: null }));
    const client = createClient(transport);
    await client.send("POST", "/p", z.unknown(), { body: { a: 1 }, idempotencyKey: "k1" });
    const init = transport.mock.calls[0]?.[1];
    const headers = new Headers(init?.headers);
    expect(init?.method).toBe("POST");
    expect(init?.body).toBe('{"a":1}');
    expect(headers.get("Content-Type")).toBe("application/json");
    expect(headers.get("Idempotency-Key")).toBe("k1");
  });
});

const session = (id: string, ended: string): UsageSession => ({
  session_id: id,
  org_id: "org_1",
  app: "a",
  revision_id: "rev_1",
  replica_id: "r",
  started_at: ended,
  ended_at: ended,
  end_reason: "client_closed",
  session_minutes: 2,
});
const report = (from: string, to: string, sessions: UsageSession[]): UsageReport => ({
  from,
  to,
  session_count: sessions.length,
  session_minutes: sessions.length * 2,
  sessions,
  unconnected_count: 1,
  unconnected: [],
});

describe("fetchUsageReport", () => {
  const from = Date.parse("2026-11-01T00:00:00Z");
  const to = Date.parse("2026-11-03T00:00:00Z");

  it("requests the UTC window and optional app filter with bounded pages", async () => {
    const transport = vi.fn<Transport>(async () => json(200, { ok: true, data: report("a", "b", []) }));
    await fetchUsageReport(createClient(transport), "org_1", { from, to, app: "voice" });
    expect(transport.mock.calls[0]?.[0]).toBe(
      "/v1/orgs/org_1/usage/report?from=2026-11-01T00%3A00%3A00.000Z&to=2026-11-03T00%3A00%3A00.000Z&app=voice&page=1",
    );
  });

  it("follows cursors past the old 4000-session limit without splitting equal timestamps", async () => {
    const transport = vi.fn<Transport>(async (url) => {
      const cursor = new URL(url, "http://x").searchParams.get("cursor");
      const n = cursor ? Number(cursor) : 0;
      return json(200, { ok: true, data: { ...report(new Date(from).toISOString(), new Date(to).toISOString(), Array.from({ length: 1000 }, (_, i) => session(`${n}-${i}`, "2026-11-02T00:00:00Z"))), next_cursor: n < 5 ? String(n + 1) : undefined } });
    });
    const merged = await fetchUsageReport(createClient(transport), "org_1", { from, to });
    expect(transport).toHaveBeenCalledTimes(6);
    expect(merged.session_count).toBe(6000);
    expect(merged.session_minutes).toBe(12000);
    expect(new Set(merged.sessions.map((s) => s.session_id)).size).toBe(6000);
    expect(merged.next_cursor).toBeUndefined();
  });

  it("refuses a repeated cursor and never returns partial totals on a failed page", async () => {
    const transport = vi.fn<Transport>(async () => json(200, { ok: true, data: { ...report("a", "b", []), next_cursor: "repeat" } }));
    await expect(fetchUsageReport(createClient(transport), "org_1", { from, to })).rejects.toThrow("did not advance");
    let calls = 0;
    const failing = vi.fn<Transport>(async () => ++calls === 1 ? json(200, { ok: true, data: { ...report("a", "b", []), next_cursor: "next" } }) : json(503, { ok: false, error: "unavailable" }));
    await expect(fetchUsageReport(createClient(failing), "org_1", { from, to })).rejects.toThrow();
  });
});

describe("sendForStream", () => {
  it("posts JSON and hands back the open response", async () => {
    const transport = vi.fn<Transport>(async () => new Response("pcm-bytes", { status: 200, headers: { "Content-Type": "audio/pcm" } }));
    const response = await createClient(transport).sendForStream("/v1/orgs/o/models/m/speech", { input: "hi" });
    await expect(response.text()).resolves.toBe("pcm-bytes");
    const [url, init] = transport.mock.calls[0] ?? [];
    expect(url).toBe("/v1/orgs/o/models/m/speech");
    expect(init?.method).toBe("POST");
    expect(init?.body).toBe(JSON.stringify({ input: "hi" }));
    expect(new Headers(init?.headers).get("Content-Type")).toBe("application/json");
  });

  it("maps a refusal with no credit to payment_required", async () => {
    const client = createClient(async () => json(402, { ok: false, data: null, error: "your credit does not cover this request" }));
    await expect(client.sendForStream("/p", {})).rejects.toMatchObject({ kind: "payment_required", status: 402, message: "your credit does not cover this request" });
  });
});
