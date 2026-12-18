// Mocked APIs for the E2E: the console's demo transport (src/api/mock) runs here in Node and
// answers every /v1 request the page makes. Signed out until the email code is verified. The
// WebRTC offer route answers 404, so the playground falls back to the WebSocket transport, which
// a routeWebSocket fake serves with the scripted realtime conversation.
import type { Page, WebSocketRoute } from "@playwright/test";
import { RT_SCRIPT } from "../src/api/mock/realtime";
import { createDemoTransport } from "../src/api/mock/transport";

export interface MockApi {
  readonly calls: string[];
  readonly sockets: string[];
}

const json = (status: number, body: unknown) => ({ status, contentType: "application/json", body: JSON.stringify(body) });

/**
 * Headless Chrome on macOS never settles getUserMedia, even with the fake-device flags, so the
 * page gets a fake microphone: a quiet 440 Hz tone from a MediaStreamAudioDestinationNode.
 */
async function fakeMicrophone(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const media = navigator.mediaDevices;
    if (!media) return;
    media.getUserMedia = async () => {
      const ctx = new AudioContext();
      const tone = ctx.createOscillator();
      const gain = ctx.createGain();
      gain.gain.value = 0.02;
      const out = ctx.createMediaStreamDestination();
      tone.connect(gain).connect(out);
      tone.start();
      return out.stream;
    };
  });
}

export async function mockApi(page: Page): Promise<MockApi> {
  await fakeMicrophone(page);
  const demo = createDemoTransport();
  const state: MockApi = { calls: [], sockets: [] };
  let signedIn = false;

  await page.route(/\/v1\//, async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname;
    state.calls.push(`${request.method()} ${path}${url.search}`);
    // The gateway is another origin (127.0.0.1), so its answers carry CORS headers.
    const cors = { "Access-Control-Allow-Origin": "http://console.test:5182", "Access-Control-Allow-Headers": "authorization, content-type", "Access-Control-Allow-Methods": "POST" };
    if (path.startsWith("/v1/realtime/") && request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: cors });
    if (path === "/v1/realtime/calls") return route.fulfill({ ...json(404, { error: { type: "invalid_request_error", code: "not_found", message: "WebRTC is not enabled here" } }), headers: cors });
    const publicPath = path.startsWith("/v1/auth/") || path.startsWith("/v1/models");
    if (!signedIn && !publicPath) return route.fulfill(json(401, { ok: false, data: null, error: "sign in first" }));
    const response = await demo(url.pathname + url.search, { method: request.method(), body: request.postData() ?? undefined, headers: request.headers() });
    if (path === "/v1/auth/email/verify" && response.ok) signedIn = true;
    if (path === "/v1/auth/session" && !signedIn) return route.fulfill(json(401, { ok: false, data: null, error: "signed out" }));
    return route.fulfill({ status: response.status, contentType: response.headers.get("Content-Type") ?? "application/json", body: Buffer.from(await response.arrayBuffer()) });
  });

  await page.routeWebSocket(/\/v1\/realtime/, (ws: WebSocketRoute) => {
    state.sockets.push(ws.url());
    const timers: NodeJS.Timeout[] = [];
    for (const [delay, event] of RT_SCRIPT) timers.push(setTimeout(() => ws.send(JSON.stringify(event)), delay));
    ws.onMessage(() => undefined);
    ws.onClose((code, reason) => {
      timers.forEach(clearTimeout);
      // With an onClose handler set, Playwright leaves acknowledging the close to the route.
      void ws.close({ code, reason });
    });
  });
  return state;
}
