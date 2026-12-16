import { defineConfig } from "astro/config";
import mdx from "@astrojs/mdx";

// docs.semafore.app: static HTML only. The site's CSP allows no third-party requests, so
// fonts are bundled, search is a build-time Pagefind index, and nothing calls an API.
export default defineConfig({
  site: "https://docs.semafore.app",
  trailingSlash: "never",
  build: { format: "file" },
  integrations: [mdx()],
  markdown: {
    shikiConfig: { theme: "github-dark-dimmed", wrap: true },
  },
  vite: {
    server: { fs: { allow: [".."] } },
  },
});
