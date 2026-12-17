// The sidebar, in reading order. Every entry is a page in src/pages; the site check fails
// on an entry without a page or a page without an entry.
export type NavItem = { slug: string; label: string };
export type NavGroup = { title: string; items: NavItem[] };

export const nav: NavGroup[] = [
  { title: "Get started", items: [
    { slug: "", label: "Overview" },
    { slug: "quickstart", label: "Quickstart" },
    { slug: "install", label: "Install the CLI" },
    { slug: "concepts", label: "Core concepts" },
    { slug: "templates", label: "Templates" },
    { slug: "engines", label: "Engines" },
  ] },
  { title: "Build an app", items: [
    { slug: "app-json", label: "The app.json file" },
    { slug: "protocols", label: "WebSocket, WebRTC, HTTP" },
    { slug: "weights", label: "Weights & artifacts" },
    { slug: "health", label: "Health checks & warmup" },
    { slug: "secrets", label: "Org secrets" },
  ] },
  { title: "Deploy & operate", items: [
    { slug: "deploy", label: "Deploy" },
    { slug: "scaling", label: "Scaling & warm replicas" },
    { slug: "recycle", label: "Recycle & isolation" },
    { slug: "logs", label: "Logs & diagnostics" },
    { slug: "lifecycle", label: "Pause, drain, replace" },
  ] },
  { title: "Sessions", items: [
    { slug: "sessions", label: "Session grants" },
    { slug: "clients", label: "Connecting clients" },
    { slug: "close-codes", label: "Close codes" },
    { slug: "capacity", label: "Capacity & 503s" },
  ] },
  { title: "Runtime SDK", items: [
    { slug: "sdk", label: "Overview" },
    { slug: "sdk/python", label: "Python" },
    { slug: "sdk/typescript", label: "TypeScript" },
    { slug: "sdk/client", label: "Browser client" },
    { slug: "sdk/actions", label: "Durable actions" },
    { slug: "sdk/protocol", label: "Protocol v1" },
  ] },
  { title: "Model APIs", items: [
    { slug: "model-apis", label: "Catalog" },
    { slug: "model-apis/auth", label: "Authentication" },
    { slug: "model-apis/voice", label: "Realtime voice" },
    { slug: "model-apis/realtime", label: "Realtime speech (preview)" },
    { slug: "model-apis/world", label: "World models" },
    { slug: "model-apis/pricing", label: "Pricing per use" },
  ] },
  { title: "Reference", items: [
    { slug: "cli", label: "sema-app CLI" },
    { slug: "app-json/reference", label: "app.json schema" },
    { slug: "api", label: "HTTP API" },
    { slug: "errors", label: "Errors" },
  ] },
  { title: "Platform", items: [
    { slug: "organizations", label: "Organizations & keys" },
    { slug: "billing", label: "Billing & usage" },
    { slug: "security", label: "Security" },
    { slug: "changelog", label: "Changelog" },
  ] },
];

export const href = (slug: string) => "/" + slug;

export function locate(slug: string) {
  for (const group of nav) {
    const index = group.items.findIndex((item) => item.slug === slug);
    if (index >= 0) return { group, item: group.items[index] };
  }
  return null;
}

/** Previous and next pages in sidebar order, for the footer links. */
export function neighbours(slug: string) {
  const flat = nav.flatMap((g) => g.items.map((item) => ({ ...item, group: g.title })));
  const i = flat.findIndex((item) => item.slug === slug);
  return { prev: i > 0 ? flat[i - 1] : null, next: i >= 0 && i < flat.length - 1 ? flat[i + 1] : null };
}
