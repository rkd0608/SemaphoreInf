import { describe, expect, it } from "vitest";
import {
  gatewayOrigin,
  MAX_OUTPUT_CHARS,
  OutputBuffer,
  parseWebRTCAdmission,
  runHttpStream,
  runWebSocket,
  sessionSocketURL,
  streamURL,
  type SocketLike,
} from "./tryApp";

const grant = `sg_${"a".repeat(64)}`;

function clock(...ticks: number[]) {
  let i = 0;
  return { now: () => ticks[Math.min(i++, ticks.length - 1)] ?? 0 };
}

describe("gatewayOrigin", () => {
  it("uses the configured origin, else the page origin", () => {
    expect(gatewayOrigin("http://127.0.0.1:8090/", "https://console.example").href).toBe("http://127.0.0.1:8090/");
    expect(gatewayOrigin(undefined, "https://console.example").href).toBe("https://console.example/");
    expect(gatewayOrigin("  ", "https://console.example").href).toBe("https://console.example/");
  });
  it("refuses plain HTTP off this machine and embedded credentials", () => {
    expect(() => gatewayOrigin("http://gateway.example", "https://x.example")).toThrow();
    expect(() => gatewayOrigin("https://u:p@gateway.example", "https://x.example")).toThrow();
  });
});

describe("session URLs", () => {
  const gateway = new URL("https://gw.example/");
  it("builds the WebSocket and stream routes", () => {
    expect(sessionSocketURL(gateway, "echo").href).toBe("wss://gw.example/v1/apps/echo/sessions");
    expect(sessionSocketURL(new URL("http://127.0.0.1:8090/"), "echo").href).toBe("ws://127.0.0.1:8090/v1/apps/echo/sessions");
    expect(streamURL(gateway, "llm", "/v1/completions").href).toBe("https://gw.example/v1/apps/llm/v1/completions");
    expect(streamURL(gateway, "llm", "").href).toBe("https://gw.example/v1/apps/llm/");
  });
  it("refuses bad app names and paths that leave the app route", () => {
    expect(() => sessionSocketURL(gateway, "../x")).toThrow();
    expect(() => streamURL(gateway, "llm", "//evil.example/x")).toThrow();
    expect(() => streamURL(gateway, "llm", "v1")).toThrow();
  });
});

describe("OutputBuffer", () => {
  it("keeps at most MAX_OUTPUT_CHARS and marks the rest dropped", () => {
    const b = new OutputBuffer();
    b.add("x".repeat(MAX_OUTPUT_CHARS - 2));
    b.add("abcd");
    expect(b.value.length).toBe(MAX_OUTPUT_CHARS);
    expect(b.truncated).toBe(true);
  });
});

describe("runHttpStream", () => {
  it("sends the grant, times the first chunk and reads the whole reply", async () => {
    let seen: RequestInit | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        c.enqueue(new TextEncoder().encode("Hel"));
        c.enqueue(new TextEncoder().encode("lo"));
        c.close();
      },
    });
    const fetcher = (async (_url: URL, init?: RequestInit) => {
      seen = init;
      return new Response(body, { status: 200 });
    }) as unknown as typeof fetch;
    const result = await runHttpStream(fetcher, new URL("https://gw.example/v1/apps/llm/"), grant, "{}", new AbortController().signal, clock(100, 130, 400));
    expect((seen?.headers as Record<string, string>).Authorization).toBe(`Bearer ${grant}`);
    expect(seen?.credentials).toBe("omit");
    expect(result).toMatchObject({ output: "Hello", firstOutputMs: 30, totalMs: 300, truncated: false });
  });
  it("reports a refusal with its status", async () => {
    const fetcher = (async () => new Response("no", { status: 503 })) as unknown as typeof fetch;
    await expect(runHttpStream(fetcher, new URL("https://gw.example/v1/apps/llm/"), grant, "{}", new AbortController().signal)).rejects.toThrow("HTTP 503");
  });
  it("refuses a malformed grant before sending", async () => {
    const fetcher = (async () => new Response("")) as unknown as typeof fetch;
    await expect(runHttpStream(fetcher, new URL("https://gw.example/"), "svc_x", "{}", new AbortController().signal)).rejects.toThrow("invalid session grant");
  });
});

class FakeSocket implements SocketLike {
  readyState = 0;
  sent: string[] = [];
  protocols: string[] = [];
  private listeners: Record<string, ((e: { data?: unknown; code?: number; reason?: string }) => void)[]> = {};
  addEventListener(type: string, listener: (e: { data?: unknown; code?: number; reason?: string }) => void) {
    (this.listeners[type] ??= []).push(listener);
  }
  emit(type: string, event: { data?: unknown; code?: number; reason?: string } = {}) {
    for (const l of this.listeners[type] ?? []) l(event);
  }
  send(data: string) {
    this.sent.push(data);
  }
  close() {
    this.readyState = 3;
  }
}

describe("runWebSocket", () => {
  it("carries the grant as the reserved subprotocol, sends once and reads until quiet", async () => {
    const socket = new FakeSocket();
    const run = runWebSocket(
      (_u, p) => {
        socket.protocols = p;
        return socket;
      },
      new URL("wss://gw.example/v1/apps/echo/sessions"),
      grant,
      "hi",
      new AbortController().signal,
      clock(0, 20, 25),
      5,
    );
    socket.readyState = 1;
    socket.emit("open");
    socket.emit("message", { data: "echo: hi" });
    socket.emit("message", { data: "done" });
    const result = await run;
    expect(socket.protocols).toEqual([`sema-grant.${grant}`]);
    expect(socket.sent).toEqual(["hi"]);
    expect(result).toMatchObject({ output: "echo: hi\ndone\n", firstOutputMs: 20, totalMs: 25 });
  });
  it("fails when the session closes before any output", async () => {
    const socket = new FakeSocket();
    const run = runWebSocket(() => socket, new URL("wss://gw.example/x"), grant, "hi", new AbortController().signal);
    socket.emit("close", { code: 1008, reason: "capacity" });
    await expect(run).rejects.toThrow("before any output (capacity)");
  });
  it("stops on abort", async () => {
    const socket = new FakeSocket();
    const controller = new AbortController();
    const run = runWebSocket(() => socket, new URL("wss://gw.example/x"), grant, "hi", controller.signal);
    controller.abort();
    await expect(run).rejects.toThrow("stopped");
  });
});

describe("parseWebRTCAdmission", () => {
  const gateway = new URL("https://gw.example/");
  const id = "b".repeat(32);
  const good = {
    session_id: id,
    signaling_url: `/v1/apps/cam/webrtc-sessions/${id}/signaling`,
    attach_ticket: `wa_${"c".repeat(64)}`,
    ice_configuration: { iceServers: [] },
  };
  it("accepts the gateway's admission and derives the wss signaling URL", () => {
    const a = parseWebRTCAdmission(gateway, "cam", good);
    expect(a.signalingURL.href).toBe(`wss://gw.example/v1/apps/cam/webrtc-sessions/${id}/signaling`);
  });
  it("refuses a signaling URL for another app or session", () => {
    expect(() => parseWebRTCAdmission(gateway, "cam", { ...good, signaling_url: `/v1/apps/other/webrtc-sessions/${id}/signaling` })).toThrow();
    expect(() => parseWebRTCAdmission(gateway, "cam", { ...good, attach_ticket: "wa_x" })).toThrow();
  });
});
