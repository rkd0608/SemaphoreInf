import { describe, expect, it } from "vitest";
import { floatToPcm16, parseRefusal, pcm16ToFloat, realtimeURL } from "./transport";

describe("realtime transport helpers", () => {
  it("builds the calls and socket URLs with the model in the query", () => {
    const gw = new URL("https://console.semafore.app/");
    expect(realtimeURL(gw, "qwen/qwen3-omni@2026-12-17", "calls").href).toBe("https://console.semafore.app/v1/realtime/calls?model=qwen%2Fqwen3-omni%402026-12-17");
    expect(realtimeURL(new URL("http://127.0.0.1:8090/"), "support-voice", "socket").href).toBe("ws://127.0.0.1:8090/v1/realtime?model=support-voice");
  });

  it("reads OpenAI-shaped refusals and Retry-After", () => {
    const r = parseRefusal(429, { error: { type: "rate_limit_error", code: "playground_daily_limit", message: "used" } }, "3600");
    expect([r.status, r.code, r.message, r.retryAfterS]).toEqual([429, "playground_daily_limit", "used", 3600]);
  });

  it("keeps the status when the body is unreadable and drops unsafe codes", () => {
    expect(parseRefusal(402, null, null).code).toBe("insufficient_credit");
    expect(parseRefusal(503, { error: { code: "<script>" } }, "soon").code).toBe("http_503");
    expect(parseRefusal(503, { error: { code: "<script>" } }, "soon").retryAfterS).toBeNull();
  });

  it("round-trips pcm16 through base64", () => {
    const pcm = floatToPcm16(new Float32Array([0, 0.5, -0.5, 1, -1, 2]));
    expect(Array.from(pcm)).toEqual([0, 16383, -16384, 32767, -32768, 32767]);
    const bytes = new Uint8Array(pcm.buffer);
    const b64 = btoa(String.fromCharCode(...bytes));
    const back = pcm16ToFloat(b64);
    expect(back[1]).toBeCloseTo(0.5, 3);
    expect(back[4]).toBe(-1);
  });
});
