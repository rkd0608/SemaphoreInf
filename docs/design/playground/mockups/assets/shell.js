// Static stand-in for the console's <Shell> (console/src/components/Shell.tsx): same markup and
// class names, so the console's own CSS styles it. Pages put their content in <div id="content">
// and set data attributes on <body>:
//   data-shell   org | anon | test     (signed-in org, anonymous visitor, test-mode key session)
//   data-nav     overview | apps | models | usage | team | keys | billing | audit | settings
//   data-credit  "4.21"   credit shown in the sidebar pill (org shells)
//   data-regime  strict | paying
//   data-label   short screen id shown bottom-right (annotation, not product UI)
// Also expands <i data-icon="name"> into the console's icon SVGs and fills generated waveforms.

const PATHS = {
  overview: "M3 13h7V3H3zM14 21h7V11h-7zM3 21h7v-4H3zM14 7h7V3h-7z",
  apps: "M12 2 3 7l9 5 9-5zM3 12l9 5 9-5M3 17l9 5 9-5",
  usage: "M4 20V10M10 20V4M16 20v-7M22 20H2",
  team: "M16 20v-1.5a4 4 0 0 0-4-4H7a4 4 0 0 0-4 4V20M9.5 10.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7M21 20v-1.5a4 4 0 0 0-3-3.85M15.5 3.65a3.5 3.5 0 0 1 0 6.7",
  key: "M15 7a4 4 0 1 1-3.9 5H8v3H5v3H2v-3.5l6.1-6.1A4 4 0 0 1 15 7M16 8h.01",
  audit: "M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01",
  settings: "M4 6h10M18 6h2M4 12h3M11 12h9M4 18h12M20 18h0M16 4v4M9 10v4M18 16v4",
  chevron: "m7 10 5 5 5-5",
  right: "m9 6 6 6-6 6",
  check: "m5 12.5 4.5 4.5L19 7.5",
  copy: "M9 9h10v11H9zM5 15V4h10",
  alert: "M12 8v5M12 16.5h.01M10.3 3.8 2.6 17a2 2 0 0 0 1.7 3h15.4a2 2 0 0 0 1.7-3L13.7 3.8a2 2 0 0 0-3.4 0",
  info: "M12 11v6M12 7.5h.01M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20",
  sun: "M12 17a5 5 0 1 0 0-10 5 5 0 0 0 0 10M12 1v2M12 21v2M4.2 4.2l1.4 1.4M18.4 18.4l1.4 1.4M1 12h2M21 12h2M4.2 19.8l1.4-1.4M18.4 5.6l1.4-1.4",
  moon: "M20.5 14.5A8.5 8.5 0 0 1 9.5 3.5a8.5 8.5 0 1 0 11 11",
  download: "M12 3v12M7 10.5l5 5 5-5M4 20h16",
  menu: "M4 7h16M4 12h16M4 17h16",
  plus: "M12 5v14M5 12h14",
  external: "M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5",
  out: "M15 4h4a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1h-4M10 16l4-4-4-4M14 12H4",
  models: "M4 12h2M8 8v8M12 5v14M16 9v6M20 11v2",
  billing: "M3 6h18v12H3zM3 10h18M7 15h4",
  search: "M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14M20 20l-4-4",
  play: "M7 5v14l11-7z",
  stop: "M7 7h10v10H7z",
  // New for Plan 39 (same 24px grid, 1.7 stroke):
  mic: "M12 3a3 3 0 0 0-3 3v6a3 3 0 0 0 6 0V6a3 3 0 0 0-3-3M5 11a7 7 0 0 0 14 0M12 18v3",
  micoff: "M3 3l18 18M9 9v3a3 3 0 0 0 5.1 2.1M15 9.3V6a3 3 0 0 0-5.9-.8M5 11a7 7 0 0 0 11.5 5.4M19 11a7 7 0 0 1-.6 2.8M12 18v3",
  x: "M6 6l12 12M18 6 6 18",
  clock: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20M12 7v5l3 2",
  lock: "M6 11h12v10H6zM8.5 11V7.5a3.5 3.5 0 0 1 7 0V11",
  bolt: "M13 2 4 14h7l-1 8 9-12h-7z",
  flask: "M9 3h6M10 3v6l-5.5 9.5A1.7 1.7 0 0 0 6 21h12a1.7 1.7 0 0 0 1.5-2.5L14 9V3M7.5 15h9",
  rocket: "M5 15c-1.5 1.3-2 5-2 5s3.7-.5 5-2M9 13l2 2M14.5 4.5C17 2 21 3 21 3s1 4-1.5 6.5L13 16l-5-5zM8 11H4l3-4h5M13 16v4l4-3v-5",
  refresh: "M20 11a8 8 0 0 0-14.5-4.5L3 9M3 4v5h5M4 13a8 8 0 0 0 14.5 4.5L21 15M21 20v-5h-5",
  pause: "M8 5v14M16 5v14",
  code: "m9 8-5 4 5 4M15 8l5 4-5 4",
  headphones: "M4 15v-3a8 8 0 0 1 16 0v3M4 15h3v5H5a1 1 0 0 1-1-1zM20 15h-3v5h2a1 1 0 0 0 1-1z",
  gift: "M4 11h16v10H4zM3 7h18v4H3zM12 7v14M12 7C10 3 7 3.5 7 5.5S10 7 12 7c2 0 5-1 5-1.5S14 3 12 7",
  sparkle: "M12 3v4M12 17v4M3 12h4M17 12h4M6 6l2.5 2.5M15.5 15.5 18 18M6 18l2.5-2.5M15.5 8.5 18 6",
  chart: "M4 20V4M4 20h16M8 16l3-4 3 2 5-7",
  globe: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20M2 12h20M12 2a15 15 0 0 1 0 20M12 2a15 15 0 0 0 0 20",
  power: "M12 3v8M6.3 7a8 8 0 1 0 11.4 0",
  link: "M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1",
};

export function icon(name, size = 16) {
  const d = PATHS[name];
  if (!d) return "";
  return `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${d}"/></svg>`;
}

const BRAND = `<svg class="brand-mark" viewBox="0 0 32 32" role="img" aria-label="Semafore"><rect width="32" height="32" rx="8" fill="var(--brand)"/><path d="M0 32 32 0v24a8 8 0 0 1-8 8Z" fill="var(--brand-2)"/></svg>`;

const WORK = [
  ["", "Overview", "overview"],
  ["apps", "Apps", "apps", "5"],
  ["models", "Models", "models", null, "New"],
  ["usage", "Usage", "usage"],
];
const MANAGE = [
  ["team", "Team", "team"],
  ["keys", "API keys", "key"],
  ["billing", "Billing", "billing"],
  ["audit", "Audit log", "audit"],
  ["settings", "Settings", "settings"],
];

function navLink([to, label, ic, count, tag], active) {
  const isActive = (to || "overview") === active;
  return `<a class="nav-link${isActive ? " active" : ""}" href="#">${icon(ic)}${label}${count ? `<span class="nav-count">${count}</span>` : ""}${tag ? `<span class="nav-tag">${tag}</span>` : ""}</a>`;
}

function sidebar(kind, active, credit, regime) {
  const brand = `<div class="brand">${BRAND}<span class="brand-name">Semafore</span><span class="brand-tag">Console</span></div>`;
  if (kind === "anon") {
    return `<aside class="sidebar" aria-label="Primary">${brand}
      <nav class="nav"><div class="nav-label">Explore</div>
        ${navLink(["models", "Models", "models", null, "New"], active)}
        <a class="nav-link" href="#">${icon("chart")}Benchmarks</a>
        <a class="nav-link" href="#">${icon("code")}Docs</a>
      </nav>
      <div class="sidebar-foot">
        <div class="pg-signup-card">
          <span>${icon("gift")}</span>
          <span><strong>$5 of free credit</strong> to talk to live models when you sign up. No card needed.</span>
          <a class="btn btn-primary btn-sm" href="#">Sign up free</a>
          <a class="btn btn-sm" href="#">Sign in</a>
        </div>
      </div></aside>`;
  }
  const org = kind === "test" ? "Northwind Labs" : "Northwind Labs";
  const pill =
    credit !== undefined
      ? `<div class="pg-credit-pill">${icon("billing")}<span>Credit <b>$${credit}</b></span><span class="badge" data-tone="${regime === "paying" ? "good" : "brand"}" data-plain>${regime === "paying" ? "Paid" : "Free"}</span></div>`
      : "";
  return `<aside class="sidebar" aria-label="Primary">${brand}
    <div class="org-switch"><button class="org-button" type="button"><span class="org-avatar">N</span><span class="org-meta"><strong>${org}</strong><span>owner</span></span>${icon("chevron", 15)}</button></div>
    <nav class="nav"><div class="nav-label">Run</div>${WORK.map((w) => navLink(w, active)).join("")}
    <div class="nav-label">Manage</div>${MANAGE.map((w) => navLink(w, active)).join("")}</nav>
    <div class="sidebar-foot">${pill}
      <div class="who"><span class="org-avatar" style="border-radius:50%">M</span><span class="who-text">maya@northwind.example</span>
      <button class="btn btn-ghost btn-icon" type="button" aria-label="Switch theme">${icon("sun")}</button></div>
    </div></aside>`;
}

// Deterministic pseudo-random heights, like console/src/lib/marketing.ts artBars.
function seeded(seed) {
  let h = 2166136261;
  for (const c of String(seed)) h = Math.imul(h ^ c.charCodeAt(0), 16777619);
  return () => {
    h = Math.imul(h ^ (h >>> 15), 2246822507);
    h = Math.imul(h ^ (h >>> 13), 3266489909);
    return ((h ^= h >>> 16) >>> 0) / 4294967296;
  };
}
function fillBars(root) {
  root.querySelectorAll("[data-bars]").forEach((el) => {
    const n = Number(el.dataset.bars);
    const rnd = seeded(el.dataset.seed ?? n);
    const pattern = el.dataset.pattern ?? ""; // e.g. "uuummmmuummm" u=user m=model .=quiet
    let html = "";
    for (let i = 0; i < n; i++) {
      const p = pattern ? pattern[Math.floor((i / n) * pattern.length)] : "m";
      const base = p === "." ? 0.06 : 0.18 + rnd() * 0.82 * Math.sin(Math.PI * ((i % 12) / 12) + 0.4) ** 2 + rnd() * 0.15;
      const cls = p === "u" ? "user" : p === "." ? "quiet" : "";
      html += `<i class="${cls}" style="height:${Math.max(6, Math.min(100, base * 100)).toFixed(0)}%"></i>`;
    }
    el.innerHTML = html;
  });
}

function mount() {
  const body = document.body;
  const kind = body.dataset.shell ?? "org";
  const content = document.getElementById("content");
  if (kind !== "none") {
    const shell = document.createElement("div");
    shell.className = "shell";
    shell.dataset.nav = "closed";
    shell.innerHTML = `${sidebar(kind, body.dataset.nav ?? "models", body.dataset.credit, body.dataset.regime)}
      <div class="main">
        ${kind === "test" ? `<div class="pg-testbar">${icon("flask", 15)} Test mode · key <span class="mono">svc_test_…4f2a</span> · CPU fakes only, free, nothing is billed · <a class="pg-link" style="color:inherit;border-color:currentColor" href="#">Leave test mode</a></div>` : ""}
        <div class="topbar"><button class="btn btn-ghost btn-icon" type="button" aria-label="Open menu">${icon("menu", 18)}</button>${BRAND}<span class="brand-name">Semafore</span>
          ${body.dataset.credit !== undefined ? `<span style="margin-left:auto" class="pg-mini num">$${body.dataset.credit}</span>` : kind === "anon" ? `<a style="margin-left:auto" class="btn btn-primary btn-sm" href="#">Sign up · $5 free</a>` : ""}</div>
        <main class="page"></main>
      </div>`;
    shell.querySelector("main").append(...content.childNodes);
    content.replaceWith(shell);
  }
  document.querySelectorAll("i[data-icon]").forEach((el) => {
    el.outerHTML = icon(el.dataset.icon, Number(el.dataset.size ?? 16));
  });
  fillBars(document);
  if (body.dataset.label) {
    const tag = document.createElement("div");
    tag.className = "mk-screen-label";
    tag.textContent = body.dataset.label;
    document.body.append(tag);
  }
}

mount();
