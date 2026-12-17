# Plan 39 R5: playground, sandbox and model catalog mockups

Static HTML/CSS mockups of the customer experience for Plan 39's open model releases. They are not
production code: nothing in `console/` or the gateway was changed. The pages link the console's own
stylesheets and fonts, so they render with its real tokens and components.

- **[design-language.md](design-language.md)**: the console's design language as built, and what the
  playground adds
- **[customer-journey.md](customer-journey.md)**: the annotated journey from first visit to a dedicated
  deploy, with the 7 funnel events
- **[design-notes.md](design-notes.md)**: why each screen looks the way it does
- **[api-gaps.md](api-gaps.md)**: fields and behaviours the screens need that R3 and R4 haven't specified
- `mockups/`: the pages. `screenshots/`: every screen at desktop (1440) and mobile (390).
  `screenshots/reference/`: the real console, for comparison

**Placeholder convention.** Every price, latency and capacity figure not yet measured by R7 has a dashed
underline (`.ph`); cards carry a PLACEHOLDER tag. The sample data is Qwen3-Omni (preview, warm),
Qwen2.5-Omni 7B (asleep), PersonaPlex 7B (playground only) and `semafore/fake-turn` (test mode).

## Screens

| Screen | Page | States (`?query`) | Screenshots |
|---|---|---|---|
| Catalog list | `01-catalog.html` | — | `01-catalog` |
| Model page, signed out: samples, conformance, licence, price, deploy calculator | `02-model-page.html` | — | `02a-model-page-anonymous` |
| Model benchmarks with method links | `02b-model-benchmarks.html` | — | `02b-model-benchmarks` |
| Model API tab: code pinned to the revision, revisions, access checklist | `02c-model-api.html` | — | `02c-model-api` |
| Playground session | `03-playground.html` | `s=ready`, `mic`, `queued`, `warming`, `connecting`, `live`, `low`, `ended` | `03a`–`03h` |
| Cold model | `04-cold-model.html` | `s=request`, `starting`, `limit`, `capped` | `04a`–`04d` |
| App Test tab | `05-app-test.html` | `mode=adapter`, `raw` | `05a-app-test-realtime`, `05b-app-test-raw-fallback` |
| Test key creation | `06a-test-key.html` | — | `06a-test-key` |
| Test-mode playground with simulate | `06b-test-playground.html` | — | `06b-test-mode-simulate` |
| Signup with $5 credit | `07a-signup.html` | — | `07a-signup` |
| First session after signup | `03-playground.html?s=ready&welcome=1` | — | `07b-first-session-ready` |
| Get code drawer | `07c-get-code.html` | — | `07c-get-code` |
| API key → first API call | `07d-api-key.html` | — | `07d-api-key-first-call` |
| Top up when credit runs low | `07e-top-up.html` | — | `07e-top-up` |
| Deploy dedicated | `07f-deploy-dedicated.html` | — | `07f-deploy-dedicated` |
| Call the dedicated copy by app name | `07g-dedicated-by-name.html` | — | `07g-dedicated-by-name` |
| Kill switch: free playground paused | `07h-playground-paused.html` | — | `07h-playground-paused` |
| Playground-only (licence under review) model | `08-non-commercial.html` | — | `08-playground-only-model` |

Each screenshot exists as `<name>-desktop.png` and `<name>-mobile.png`. The reasoning behind each screen
is in [design-notes.md](design-notes.md); its **Gap** items are collected in `api-gaps.md`.

## How to view and re-shoot

The pages use relative paths to `console/src/styles/`, so serve from the **repository root**:

```bash
python3 -m http.server 8791 --bind 127.0.0.1
```

Then open `http://127.0.0.1:8791/docs/design/playground/mockups/03-playground.html?s=live`.

To regenerate the screenshots (uses the installed Google Chrome headless over CDP; Node 22+; no npm installs):

```bash
docs/design/playground/tools/shoot-all.sh
```

Pass a prefix to shoot only some screens, e.g. `tools/shoot-all.sh 03`. The list lives in
`tools/screens.txt`.

## Files

- `mockups/assets/mock.css`: the `pg-` additions and mockup annotations, loaded after the console CSS
- `mockups/assets/shell.js`: a static copy of the console shell (sidebar, top bar, test banner)
- `mockups/assets/pg.js`: sample model data and the renderers for the model header and the playground
  session (one component for the catalog, app and test hosts)
- `mockups/assets/fonts/`: Geist, Geist Mono and Instrument Serif (Latin subsets) with their OFL licences,
  copied from the console's fontsource packages
