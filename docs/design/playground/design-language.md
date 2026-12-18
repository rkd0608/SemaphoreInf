# Console design language (as built) and the playground's additions

Plan 39 R5. I took this from the running console (`console/`, demo mode) and its stylesheets, not from a
spec. Reference screenshots of the real console are in `screenshots/reference/`. The mockups link the
console's own CSS files directly (`console/src/styles/*.css`), so they show the real tokens, components
and fonts. Only `mockups/assets/mock.css` is new.

## Foundations

| | What the console uses |
|---|---|
| Stack | React 19, Vite, TanStack Query; plain CSS in `console/src/styles/` (`tokens.css`, `base.css`, `components.css`, `models.css`, `auth.css`) |
| Theme | Dark by default, with a light theme via `data-theme`. Near-black surfaces (`--bg`, `--surface`, `--surface-2`, `--surface-3`), hairline borders (`--border`), three text levels (`--text`, `--text-2`, `--text-3`) |
| Brand | `--brand` #f2b544 (amber) and `--brand-2` #e5533d (vermilion). Used sparingly: the logo mark, the active nav tag, focus, primary emphasis |
| Status tones | `good` / `warn` / `bad` / `info`, each with a `-bg` tint. Badges, notices, meters and dots all use the same tone names |
| Type | **Geist** (UI), **Geist Mono** (ids, refs, code, numbers in logs), **Instrument Serif** (display: page titles, KPI values, big numbers). The serif is the console's signature; body text is never serif |
| Radii | 7 / 10 / 14 px (`--radius-sm`, `--radius`, `--radius-lg`) |
| Shell | 252 px sidebar: brand, org switcher, *Run* and *Manage* nav groups, footer with user and theme toggle. Under 900 px it becomes a top bar with a menu button |
| Page anatomy | `page-head` (eyebrow / breadcrumb, serif title with badges, one-line `page-sub`, `head-actions` on the right), then `tabs`, then cards on a grid |

## Components I reused unchanged

`.btn` (default, `btn-primary` = light fill, `btn-ghost`, `btn-sm`, `btn-icon`), `.segmented` (pressed state),
`.card` with `card-head` / `card-title` / `card-note` / `card-body`, `.kpi` (label, serif value, foot),
`.meter`, `.badge[data-tone]`, `.chip`, `table.data`, `.tabs`, `.field` / `.input` / `.select`,
`.check` (bordered radio or checkbox rows), `dialog.modal` (+ `.wide`), `.secret` (one-time secret),
`.notice[data-tone]`, `.facts` (dt/dd grid), `.log`, `.empty`, `.live-dot`, `.freshness`. From the Models
pages: `.model-card`, `.model-art`, `.search`, `.catalog-bar`, `.nav-tag`, `.code-block`, `.amounts`. From
sign-in: the `.au-*` two-panel layout.

## Patterns the console already has, which the playground follows

- **Honest status words.** Badges say what is true ("Serving", "Starting", "Preview") with a tone. They
  don't use marketing language.
- **Numbers in serif, units small.** KPI values are Instrument Serif with a `<small>` unit in sans.
- **One primary action per view.** The light-filled `btn-primary` is used once per screen. Everything else
  is outlined.
- **Notices explain consequences.** A `notice` says what happens and what to do, in one or two sentences.
- **Mono for anything you might paste:** model refs, key prefixes, event names, end reasons, codes.

## What the playground adds (`mock.css`, all prefixed `pg-`)

| Addition | Why it's needed |
|---|---|
| `pg-meterbar`: a 7-cell strip with the session state, time / cap, cost, credit left (with a cut-off marker), first audio, RTT, and End | The live meter the design requires. It reuses KPI typography at a smaller size |
| `pg-steps`: credit check → queue → start → connect → live → ended, with "free" labels | Shows where the clock starts, so queueing and warm-up are visibly free |
| `pg-talk-btn` (mic / speaking / muted states) and `pg-level` | The talk-first control. It's the largest element on mobile |
| `pg-transcript` / `pg-turn` with per-turn first-audio latency; `pg-events`, a raw event log with direction, `semafore.*` highlighting and expandable JSON | Transcript beside the event log. The log rows use `.log` colours |
| `pg-controls` with "locked for this session" marks and a "Not shown because…" line | Controls generated from `capabilities`. Missing features are explained rather than silently hidden |
| `pg-ended` with `pg-reason` | Typed end reason (`end_reason`, close code) in plain words, then the next actions |
| `pg-wait` (main + side), `pg-phases`, `pg-progress`, `pg-big-num` | Cold start, queue and paused screens: one honest ETA, the phases, what you can do meanwhile |
| `pg-drawer` | Get code as a right-hand drawer, so the session stays visible behind it |
| `pg-calc`, `pg-range`, `pg-breakeven` | Break-even calculator for deploying a dedicated copy |
| `pg-testbar` (striped warn banner), `data-shell="test"` | Test mode can't be mistaken for live |
| `pg-temp[data-temp]` | Warm / asleep / starting dot shared by the catalog cards and the model header |
| `.ph` and `.ph-tag` | **Placeholder marking.** Every price, latency and capacity figure R7 has not measured yet has a dashed underline, and the cards say PLACEHOLDER |
| `.mk-*` | Annotation boxes and the screen label. Mockup-only, never shipped |

Mobile (≤700 px): the playground becomes talk-first. The meter shrinks to 3 cells and a large talk button
sits on top. Transcript, events, settings and code move behind `pg-mtabs`.

## Rules for building it for real

1. Keep everything in the console's tokens. The `pg-` styles only compose existing variables; no new
   colours were introduced.
2. Build each `pg-` block as a React component next to `console/src/pages/models/` and the app Test tab.
   The playground is one component used by three hosts: catalog, app, and test mode.
3. Remove the `.ph` marking only when the number comes from a measured source (R7 report, catalog field).
