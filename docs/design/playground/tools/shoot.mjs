// Full-page screenshots with the system Chrome over the DevTools protocol. No npm dependencies.
// Usage: node shoot.mjs <jobs.json>
// jobs.json: [{ "url": "...", "out": "path.png", "width": 1440, "height": 900, "full": true,
//               "theme": "dark"|"light", "mobile": false, "waitMs": 400,
//               "click": "css selector to click first", "clip": {x,y,width,height} }]
import { spawn } from "node:child_process";
import { readFileSync, writeFileSync, mkdtempSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

const CHROME = process.env.CHROME ?? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const PORT = 9333 + Math.floor(Math.random() * 400);
const jobs = JSON.parse(readFileSync(process.argv[2], "utf8"));

const profile = mkdtempSync(join(tmpdir(), "shoot-"));
const chrome = spawn(CHROME, [
  "--headless=new",
  `--remote-debugging-port=${PORT}`,
  `--user-data-dir=${profile}`,
  "--hide-scrollbars",
  "--allow-file-access-from-files",
  "--force-color-profile=srgb",
  "about:blank",
], { stdio: "ignore" });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function target() {
  for (let i = 0; i < 50; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${PORT}/json/list`)).json();
      const page = list.find((t) => t.type === "page");
      if (page) return page.webSocketDebuggerUrl;
    } catch {}
    await sleep(150);
  }
  throw new Error("Chrome did not start");
}

const ws = new WebSocket(await target());
await new Promise((r) => ws.addEventListener("open", r, { once: true }));
let id = 0;
const pending = new Map();
const waiters = [];
ws.addEventListener("message", (e) => {
  const msg = JSON.parse(e.data);
  if (msg.id && pending.has(msg.id)) {
    const { resolve, reject } = pending.get(msg.id);
    pending.delete(msg.id);
    msg.error ? reject(new Error(JSON.stringify(msg.error))) : resolve(msg.result);
  } else if (msg.method) {
    for (const w of waiters.splice(0)) w(msg);
  }
});
const send = (method, params = {}) =>
  new Promise((resolve, reject) => {
    const n = ++id;
    pending.set(n, { resolve, reject });
    ws.send(JSON.stringify({ id: n, method, params }));
  });
const once = (name) =>
  new Promise((resolve) => {
    const check = (msg) => (msg.method === name ? resolve(msg) : waiters.push(check));
    waiters.push(check);
  });

await send("Page.enable");
await send("Runtime.enable");
for (const job of jobs) {
  const width = job.width ?? 1440;
  const height = job.height ?? 900;
  const mobile = job.mobile ?? width < 600;
  await send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: job.scale ?? 1, mobile });
  await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: job.theme ?? "dark" }, { name: "prefers-reduced-motion", value: "reduce" }] });
  if (job.initScript) await send("Page.addScriptToEvaluateOnNewDocument", { source: job.initScript });
  const loaded = once("Page.loadEventFired");
  await send("Page.navigate", { url: job.url });
  await loaded;
  if (job.theme === "light") await send("Runtime.evaluate", { expression: "document.documentElement.dataset.theme='light'" });
  await send("Runtime.evaluate", { expression: "document.fonts.ready.then(()=>1)", awaitPromise: true });
  await sleep(job.waitMs ?? 500);
  if (job.click) {
    // Click an element (e.g. to open a select's option list) before the shot.
    const { result: r } = await send("Runtime.evaluate", { expression: `(()=>{const e=document.querySelector(${JSON.stringify(job.click)});e.scrollIntoView({block:"center"});const b=e.getBoundingClientRect();return [b.x+b.width/2,b.y+b.height/2]})()`, returnByValue: true });
    const [x, y] = r.value;
    for (const type of ["mousePressed", "mouseReleased"]) await send("Input.dispatchMouseEvent", { type, x, y, button: "left", clickCount: 1 });
    await sleep(400);
  }
  let clip = job.clip ? { ...job.clip, scale: 1 } : undefined;
  if (!clip && job.full !== false) {
    const { result } = await send("Runtime.evaluate", { expression: "Math.max(document.documentElement.scrollHeight, document.body.scrollHeight)", returnByValue: true });
    const full = Math.max(height, Math.ceil(result.value));
    await send("Emulation.setDeviceMetricsOverride", { width, height: full, deviceScaleFactor: job.scale ?? 1, mobile });
    await sleep(200);
    clip = { x: 0, y: 0, width, height: full, scale: 1 };
  }
  const shot = await send("Page.captureScreenshot", { format: "png", captureBeyondViewport: true, ...(clip ? { clip } : {}) });
  mkdirSync(dirname(job.out), { recursive: true });
  writeFileSync(job.out, Buffer.from(shot.data, "base64"));
  console.log(`${job.out} ${width}w`);
}
ws.close();
chrome.kill();
