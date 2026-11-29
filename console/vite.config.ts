import react from "@vitejs/plugin-react";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";
import { allowProxied } from "./dev/proxyGuard.ts";

// The local API credential stays in this process. It is added to proxied requests here and is
// never exposed to browser code (no VITE_ prefix, so Vite does not bundle it).
const apiTarget = process.env.SEMA_API_URL ?? "http://127.0.0.1:8080";
const token = process.env.SEMA_CONSOLE_TOKEN ?? "";

const guardProxy = (): Plugin => ({
  name: "sema-proxy-guard",
  configureServer(server) {
    server.middlewares.use((req, res, next) => {
      if (req.url?.startsWith("/v1") && !allowProxied(req.headers)) {
        res.statusCode = 403;
        res.setHeader("Content-Type", "application/json");
        res.end(JSON.stringify({ ok: false, data: null, error: "the local console proxy only serves the console itself" }));
        return;
      }
      next();
    });
  },
});

export default defineConfig({
  plugins: [react(), guardProxy()],
  server: {
    host: "127.0.0.1",
    port: 5173,
    proxy: {
      "/v1": {
        target: apiTarget,
        changeOrigin: true,
        configure: (proxy) => {
          proxy.on("proxyReq", (req) => {
            req.removeHeader("cookie");
            req.removeHeader("origin");
            // The test page's own short-lived key (Bearer svc_…) is kept; anything else gets the
            // local console credential.
            const own = String(req.getHeader("authorization") ?? "");
            if (token !== "" && !own.startsWith("Bearer svc_")) req.setHeader("authorization", `Bearer ${token}`);
          });
        },
      },
    },
  },
  build: { sourcemap: false, target: "es2022" },
  test: {
    environment: "node",
    include: ["src/**/*.test.ts", "dev/**/*.test.ts"],
    coverage: {
      include: ["src/lib/**", "src/api/**", "dev/**"],
      exclude: ["src/api/mock/**", "src/api/hooks.ts", "src/api/runtime.ts", "src/lib/theme.ts", "src/lib/useLiveHistory.ts", "**/*.test.ts"],
    },
  },
});
