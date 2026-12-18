// E2E for the realtime console (Plan 39 R5) against mocked APIs: the console's own demo fixtures
// answer /v1 over page.route, and the realtime socket is a routeWebSocket fake. Uses the installed
// Google Chrome (channel "chrome"), so no browser download is needed.
import { defineConfig } from "@playwright/test";

const ORIGIN = "http://console.test:5182";

export default defineConfig({
  testDir: "e2e",
  timeout: 120_000,
  expect: { timeout: 15_000 },
  retries: 0,
  reporter: [["list"]],
  outputDir: "e2e/.results",
  use: {
    baseURL: ORIGIN,
    channel: "chrome",
    headless: true,
    viewport: { width: 1360, height: 900 },
    launchOptions: {
      args: [
        "--host-resolver-rules=MAP console.test 127.0.0.1",
        `--unsafely-treat-insecure-origin-as-secure=${ORIGIN}`,
        "--use-fake-device-for-media-stream",
        "--use-fake-ui-for-media-stream",
        "--autoplay-policy=no-user-gesture-required",
      ],
    },
  },
  webServer: {
    command: "npx vite --config e2e/vite.e2e.config.ts",
    url: "http://127.0.0.1:5182",
    reuseExistingServer: false,
    timeout: 60_000,
    env: { VITE_SEMA_REALTIME_CONSOLE: "1", VITE_SEMA_DEMO: "", VITE_SEMA_GATEWAY_URL: "http://127.0.0.1:5182", SEMA_API_URL: "http://127.0.0.1:9" },
  },
});
