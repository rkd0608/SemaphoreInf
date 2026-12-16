// Checks the built site (dist/) before it is published:
//   1. every internal link and #anchor resolves to a built page and an element id;
//   2. no placeholder text (TODO, TBD, FIXME, lorem ipsum, "coming soon" outside the notice);
//   3. no value that exists only in the console's demo data (console/src/api/mock) appears on
//      a page; strings the real code also uses (scopes, header names) are vocabulary, not data;
//   4. the sidebar (src/nav.ts) and the built pages match one to one;
//   5. every Model APIs page carries the "Not available yet" notice.
// Usage: node scripts/check-site.mjs [distDir]. Exits 1 with a list of problems.
import { readFileSync, readdirSync, statSync, existsSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const site = path.resolve(here, "..");
const dist = path.resolve(process.argv[2] ?? path.join(site, "dist"));
const problems = [];

const walk = (dir) => readdirSync(dir).flatMap((name) => {
  const full = path.join(dir, name);
  return statSync(full).isDirectory() ? (name === "pagefind" || name === "_astro" ? [] : walk(full)) : [full];
});
const pages = walk(dist).filter((f) => f.endsWith(".html"));
if (pages.length === 0) {
  console.error(`no pages in ${dist}; build first`);
  process.exit(1);
}
const urlOf = (file) => "/" + path.relative(dist, file).replace(/\.html$/, "").replace(/(^|\/)index$/, "");
const html = new Map(pages.map((f) => [urlOf(f).replace(/\/$/, "") || "/", readFileSync(f, "utf8")]));
const ids = new Map([...html].map(([u, h]) => [u, new Set([...h.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]))]));
const article = (h) => (h.match(/<article[\s\S]*<\/article>/) ?? [""])[0];
const text = (h) => article(h).replace(/<script[\s\S]*?<\/script>/g, "").replace(/<[^>]+>/g, " ").replace(/&[a-z#0-9]+;/g, " ");

// 1. Links.
for (const [url, h] of html) {
  for (const [, raw] of h.matchAll(/\shref="([^"]+)"/g)) {
    if (/^(https?:|mailto:)/.test(raw) || raw.startsWith("/_astro/") || raw.startsWith("/pagefind/") || /\.(svg|css|js)$/.test(raw)) continue;
    const [p, hash] = raw.split("#");
    const target = p === "" ? url : (p.replace(/\/$/, "") || "/");
    if (!html.has(target)) { problems.push(`${url}: link to missing page ${raw}`); continue; }
    if (hash && !ids.get(target).has(decodeURIComponent(hash))) problems.push(`${url}: link to missing anchor ${raw}`);
  }
}

// 2. Placeholders.
for (const [url, h] of html) {
  const body = text(h.replace(/<aside class="callout soon"[\s\S]*?<\/aside>/g, ""));
  // Model APIs pages carry the notice and name the catalog's real coming_soon status.
  const words = [/\bTODO\b/, /\bTBD\b/, /\bFIXME\b/, /lorem ipsum/i, /\bXXX\b/];
  if (!url.startsWith("/model-apis")) words.push(/coming soon/i);
  for (const word of words) {
    if (word.test(body)) problems.push(`${url}: placeholder text ${word}`);
  }
}

// 3. Console demo data: distinctive string literals from the mock files.
const mockDir = path.resolve(site, "../console/src/api/mock");
if (existsSync(mockDir)) {
  const common = /^(true|false|null|live|ready|healthy|running|failed|pending|websocket|webrtc|http_stream|reuse|restart_after_session|speech|world_model|active|owner|admin|member|developer|viewer|application\/json)$/;
  const literals = new Set();
  for (const file of readdirSync(mockDir).filter((f) => f.endsWith(".ts") && !f.endsWith(".test.ts"))) {
    for (const [, value] of readFileSync(path.join(mockDir, file), "utf8").matchAll(/"([^"\n]{8,80})"/g)) {
      if (!common.test(value) && /[a-z]/i.test(value) && !/^[a-z_.]+$/.test(value) && !value.includes("${")) literals.add(value);
    }
  }
  const repo = path.resolve(site, "..");
  const skip = new Set(["node_modules", "dist", "target", ".venv", ".git", "mock", "generated", "docs-site", "coverage"]);
  const sources = (dir) => readdirSync(dir).flatMap((name) => {
    if (skip.has(name)) return [];
    const full = path.join(dir, name);
    const st = statSync(full);
    if (st.isDirectory()) return sources(full);
    return /\.(go|ts|tsx|py|rs|json|md)$/.test(name) && st.size < 2_000_000 ? [full] : [];
  });
  const real = ["pkg", "cmd", "sdk", "apps", "console/src", "docs"]
    .map((d) => path.join(repo, d)).filter(existsSync)
    .flatMap(sources).map((f) => readFileSync(f, "utf8")).join("\n");
  for (const value of literals) if (real.includes(value)) literals.delete(value);
  for (const [url, h] of html) {
    const body = article(h);
    for (const value of literals) if (body.includes(value)) problems.push(`${url}: console demo value "${value}"`);
  }
}

// 4. Sidebar and pages match.
const nav = readFileSync(path.join(site, "src/nav.ts"), "utf8");
const slugs = new Set([...nav.matchAll(/slug: "([^"]*)"/g)].map((m) => "/" + m[1]).map((u) => u.replace(/\/$/, "") || "/"));
for (const slug of slugs) if (!html.has(slug)) problems.push(`sidebar entry ${slug} has no page`);
for (const url of html.keys()) if (!slugs.has(url) && url !== "/404") problems.push(`page ${url} is not in the sidebar`);

// 5. Model APIs notice.
for (const [url, h] of html) {
  if (url.startsWith("/model-apis") && !/<aside class="callout soon"[\s\S]*?Not available yet[\s\S]*?Coming soon\./.test(h)) {
    problems.push(`${url}: missing the "Not available yet. Coming soon." notice`);
  }
}

if (problems.length) {
  console.error(problems.map((p) => "✗ " + p).join("\n") + `\n\n${problems.length} problem(s) in ${html.size} pages`);
  process.exit(1);
}
console.log(`✓ ${html.size} pages: links, anchors, placeholders, demo data, sidebar and notices check out`);
