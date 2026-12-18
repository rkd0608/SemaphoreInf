// The console's dev server for the Playwright E2E: the realtime console flag on, served as
// http://console.test:5182 (a hosted-looking name, so the email sign-in flow shows; Chrome maps
// it to 127.0.0.1). Every /v1 call is answered by the test's page.route mock, never the proxy.
import { mergeConfig } from "vite";
import base from "../vite.config.ts";

export default mergeConfig(base, {
  server: { host: "127.0.0.1", port: 5182, strictPort: true, allowedHosts: ["console.test"] },
});
