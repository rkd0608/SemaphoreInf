# CLI fix-first defects and terminal output layer (2026-12-16)

Local only: no hosted, AWS or GPU resources. The tests ran against a disposable Postgres 17 in the
session scratchpad with `shared_preload_libraries=pg_stat_statements` and `track_io_timing=on`,
the settings `TestPgDatabaseSettingsAndIdleReadbackWithPoolParameters` expects. The cluster was
stopped afterwards.

## Changes

- **Help shows each action's own flags.** `flag_help.go` scopes `--help` for the shared flag sets
  of `app`, the organization commands, `auth`/`whoami` and `validate`. Parsing is unchanged.
- **Operator commands are hidden** from `help` and shell completion (`operator: true` in
  `cli.go`); `sema-app help --all` lists them.
- **`app output` is no longer advertised.** The setting was removed on purpose
  (`TestOrganizationAppOutputSettingRemoved`); help and completion still offered it.
- **Exit codes.** A deploy wait that runs out exits 5 (`timeoutError`). Ctrl-C during
  `deploy` or `app logs --follow` exits 130 (`errInterrupted`, printed silently after the
  existing "Stopped waiting" line).
- **Sign-in errors include the API's reason** (`authRequest` reads the error envelope).
- **`version --output json`**; `validate` accepts `--output json` (it always prints JSON).
- **Quickstart header** corrected to `X-Semaphore-Session-ID`.
- **`cmd/sema-app/term`**: mode detection (termios ioctl via `golang.org/x/sys`, `NO_COLOR`,
  `TERM=dumb`, `CI`, locale), the palette in 256-colour and truecolor, glyphs with ASCII fallbacks,
  80-column step lines, the signal-lamp spinner, and golden files for plain, NO_COLOR, 256-colour
  and truecolor. Errors on a terminal render as a failure block; piped stderr keeps
  `sema-app: <error>` byte for byte.

## Finding: deploy cannot update a running app

`TestPgDeployUploadsWeightsAndDeploysFromTheProject` now changes `app.json` and deploys again.
The API answers 409 "stage replacements through the deployments endpoint"
(`appdir.ErrOrgStageRequired`). This is Plan 29 milestone 3, still open. Deploy now explains the
refusal and prints the `deployment stage` / `status` / `promote` commands (exit 2). Wiring deploy
through stage, wait and promote was considered.

**Decision (user, 2026-12-16): keep updates manual.** `deploy` does not stage, wait or promote a
changed release itself; it refuses with the three `deployment` commands to run. Revisit only on a
new explicit decision.

## Test results

`SEMA_TEST_PYTHON=runner/.venv/bin/python SEMA_TEST_PG=… go test -race ./cmd/sema-app/... ./pkg/appapi/...`:
`term` and `appapi` pass. `cmd/sema-app` passes except `TestGatewayStreamsHTTPAppOnCPU`, which
fails intermittently under `-race` (round 1 waits for the `restart_after_session` replica; see
phase 3). It calls no changed code.

## Phase 2: measured values on screen (2026-12-16)

On a terminal (`term.Detect` on stdout or stderr), the CLI now shows only values it measured.
Any other writer gets the historical text byte for byte, and JSON output is unchanged.

- **deploy** (`deploy_view.go`): a header, then one step per trace phase, each with its own
  measured time.
  - *Build:* steps and cache hits parsed from BuildKit's plain log (`buildkit_log.go`). The
    spinner names the running Dockerfile step. A failed build prints the last 20 log lines.
  - *Upload:* total, sent and already-uploaded bytes, read from the upload's own report. That
    report is saved beside the timing report as `<attempt>-upload.json`.
  - *Submit and wait:* the revision, replica phases as they change, and replica failures.
  - *Live:* the revision with its ready slots, the session endpoint, and total time.
  - Test fakes provide no measurements, so their steps show no detail rather than invented ones.
- **connect** (`connect_view.go`): the grant, first output and completion as steps with their
  measured times. Attempts are counted as grants minted (one per dial) and kept out of JSON.
- **term**: `Spinner.SetLabel` and `Spinner.Println`.
- Golden: `cmd/sema-app/testdata/deploy_styled.golden` (times normalised to `T`).

The race-mode suite on local Postgres passed except the same `TestGatewayStreamsHTTPAppOnCPU`
flake (see phase 3: it is a timing race, not package load). `TestPgDeployUploadsWeightsAndDeploysFromTheProject` exercised the real upload
report path.

Not yet styled: remote build deploy (`--remote-build`), `run`, `init`, and the other screens
(phase 4). The API additions are phase 3.

## Phase 3: API additions and delete confirmation (2026-12-16)

The user approved all seven proposed API additions and the delete confirmation. Each value
comes from a stored record; none is estimated.

| Addition | Source | Test |
|---|---|---|
| `code` and `docs` (`errors#<code>`) on API errors | `pkg/appapi/error_codes.go`; org errors use specific codes (`stage_required`, `candidate_unready`, …), other errors a generic code for their status. HTTP statuses unchanged. | `pkg/appapi/error_codes_test.go` |
| `spec_summary` on app status and the app list | the active revision's stored spec | `TestPgAppRuntimeStatusShowsPreparationSlotsAndCleanup` |
| `launched_at` per replica | the allocation's `created_at` | same |
| `image` per deployment row | the revision's `resolved_image.reference` | same (staged, listed, read) |
| `session_minutes` on session end | the session's `app_usage` row, once settled; absent before | `TestPgOrgEnd*` |
| `session_id` on streamed log lines | the one session connected to that replica at the line's time; empty if none or more than one. Never taken from the agent. | `TestPgLogLinesNameTheServingSession` |
| `actor_label` on audit events | a member's email or a service key's name; empty for system and operator actors | `TestPgRegistryPushAuthorization` |

CLI: `apiErrorDetail` reads the code (validated `^[a-z][a-z_]{0,62}[a-z]$`); a terminal failure
block shows it; deploy's changed-spec refusal matches `stage_required` (or a bare 409 from an
older server).

`app delete` (`app_delete_confirm.go`): at a terminal it asks for the app's name; `--yes` skips
the question; without a terminal and without `--yes` it refuses with exit 2 and deletes nothing.
`docs/quickstart.md` says so. Tests: `TestConfirmAppDelete`, `TestAppDeleteWithoutYesRefusesWhenPiped`.

`SEMA_TEST_PYTHON=… SEMA_TEST_PG=… go test -race ./cmd/sema-app/... ./pkg/appapi/... ./pkg/directory/appdir/...`
on local PostgreSQL 17: `term`, `appapi` and `appdir` pass. `cmd/sema-app` passes except
`TestGatewayStreamsHTTPAppOnCPU`: under `-race` it fails 3 runs in 6, also when run alone, with
round 1 answered 503 before the restarted replica is ready. Its code path is unchanged by
phases 1 to 3; it is an existing test timing race, not a regression.

The CLI displays these fields from phase 4 on.

## Phase 4: every customer screen redesigned (2026-12-16)

The rule for every screen: in a terminal, draw it; piped or in CI, print exactly the bytes
printed before; with `--output json`, print JSON. Every value shown comes from the API reply,
the local project, or a measurement the CLI made. Nothing is estimated or filled in.

**Organization API replies** (`screens*.go`): `callOrganizationAPI` passes the reply to
`printReply`. That draws a screen only when stdout is a terminal and the reply decodes into the
server's own `appdir` type; otherwise it prints the indented JSON as before. App output in
screens goes through `inert()`, which replaces control characters.

| Screens | Commands |
|---|---|
| table, card, slot meter, replica table | `app list`, `app status`; `app pause`/`resume`/`suspend` lead with the action |
| one-line results | `app drain` (`WorkerRelease`), `app replace` (`WorkerReplacement`) |
| state tables and steps | `deployment list/status/stage/promote/cancel/rollback`, `deployment revision` |
| bars per day, totals | `app usage` (report bars cover only the page when a cursor exists) |
| startup phase checklist, newest failure first | `app diagnostics` |
| styled log lines with worker colour and session | `app logs` (and `--follow`) |
| grant, end steps (Requested → Ended → Settled) | `session grant`, `session end` |
| org, members, audit, archive, keys, secrets, invites | `org …`, `org-key …`, `org-secret create`, `invite …` |

**Other commands**

| Command | Terminal form | Real source |
|---|---|---|
| `auth login` | code spaced out for comparison, spinner while waiting | the device grant |
| `auth logout`, `whoami`, `auth sessions` | result line; identity card; sessions table with this CLI marked | session API replies |
| `init` | asks for a starter when `--template` is absent and stdin is a terminal; file tree with a note per file | the starter's own file list |
| `run` | measured build (BuildKit steps, cached count), gateway, then **Ready** | Ready is printed only when the local control address's `GET /status` reports `ready`, polled with the run's control token |
| `upgrade`, `version` | download, verify, install steps; header with the upgrade check | `replaceWithRelease` checks SHA256SUMS and runs the new binary's `version` before the rename |
| `doctor` | each check with its finding, advice below | the checks' own details |
| `validate` | points at the line and value of a decode error; type errors say what the field takes | `json.UnmarshalTypeError`/`SyntaxError` offsets, unknown-field names |
| `completion` | how to install it; piped, the script itself | bash and zsh install lines loaded in real shells; fish not available here |
| `console` | where it is opening | the link |
| `image publish` | push, verify, proof, pinned digest | registry verification |
| `artifact upload/status`, `artifact import` | per-file stored meter; import line follows the job's copied bytes | upload status; each poll of the import job |
| `deploy --remote-build`, `deploy-operation` | operation card, dim build log, state steps, live line | the durable operation and its log pages |
| `org-secret create` | value read with echo off at a terminal | piped input read as before |

**Tests.** `TestScreensGolden` renders 30 fixtures in three modes (no colour, ASCII, 256
colour). It checks each line fits 80 columns and that the ASCII mode contains only ASCII, and
compares the output with `testdata/screens/*.golden`. Direct tests cover login, whoami,
sessions, init (with the real echo starter), the starter question, doctor, validate (real
starter spec with injected errors), completion, run readiness (the real `controlHandler`), the
import view, upload status, the operation card and the remote header.
`TestReadHiddenDoesNotEcho` types a secret into a real pseudo-terminal: the secret is read and
never echoed. A control check confirms that echo returns afterwards and is seen.
`TestPgDeployUploadsWeightsAndDeploysFromTheProject` fetches 11 real replies from a running API
and PostgreSQL (app list/status, deployment list/revision, diagnostics, logs, usage, org
list/members/audit, org keys). It renders each one: every reply must draw a screen, and screens
that name the app must name it.

The golden tests first set `TZ=UTC` only. That has no effect once Go has loaded the local time
zone, and the console tests load it, so five goldens failed when run with them. The tests now
pin `time.Local` for their duration.

**Checked with the real binary in a pseudo-terminal:**

- `version`, `doctor` (hosted check pointed at loopback), `init` with the starter question
  answered after the prompt, `completion zsh`, and `validate` on a bad and a good spec. Piped
  output of each matched the old format.
- `run` on the echo starter: 3-step build in 10.1s; the gateway; **Ready** 1.2s later, after
  the real health check; Ctrl-C exited 0.

Not checked at a terminal against a live service: `image publish` (needs a registry),
`artifact upload/import`, `deploy --remote-build`, `org-secret create`. Their screens are unit
tested and their plain output is covered by the existing tests.

`SEMA_TEST_PYTHON=… SEMA_TEST_PG=… go test -race -count=1 ./cmd/sema-app/... ./pkg/appapi/... ./pkg/directory/appdir/...`
on local PostgreSQL 17: `term`, `appapi` and `appdir` pass. In `cmd/sema-app`, one test
fails: `TestGatewayStreamsHTTPAppOnCPU`, with the same symptom as in phase 3 (round 1 answered
503). This is the existing timing race noted above; no phase 4 change touches the gateway.

## Phase 5: the docs site (docs.semafore.app), built locally

Decided 2026-12-16 with the user: Astro in its own folder (`docs-site/`), static HTML with a
Pagefind index; Model APIs pages are built in full from the mockups' structure, each opening
with the notice "Not available yet. Coming soon."

**What exists.** 38 pages, one per sidebar entry (`docs-site/src/nav.ts`): get started, build an
app, deploy & operate, sessions, Runtime SDK, Model APIs, reference and platform. Styles import
the console's `tokens.css` and bundled fonts; the site makes no third-party requests.

**Where the facts come from.**

- `/cli`, `/app-json/reference` and `/errors` are generated. `TestDocsReferenceInSync`
  (`cmd/sema-app/docs_gen_test.go`) builds the CLI, reads every customer command's and action's
  `--help`, reads `appspec.Spec` by reflection with its field comments and the defaults `Parse`
  fills in, and takes `appapi.ErrorCodes` and the new `cliExitCodeTable`. It fails when
  `docs-site/src/generated` is stale, and on any flag line it cannot parse.
  `TestExitCodeTableMatchesCLIExitCode` keeps the exit-code table equal to `cliExitCode`.
- `pkg/appspec` field comments now state each field's meaning and the limits `Validate`
  enforces (comments only; spec digests unchanged, appspec tests pass).
- `/api` lists the 111 customer routes; `pkg/appapi/docs_routes_test.go` parses the route
  registrations (including built patterns) and fails when one is missing from the page,
  with an explained exclusion list for operator and internal routes. No database needed.
- Other pages were written from the code they cite at the foot of each page; samples are the
  repository's files, read at build time by `CodeFile`.

**CLI defects found by generating the reference, fixed:**

- `sema-app run --help` refused with "no app.json here"; it now prints run's options.
- `auth login/logout/sessions --help` printed `sema-app login`; `upgrade --help` printed
  `upgrade`. They print their real command path; `auth sessions` names `revoke ID`.
- `auth login --help` showed `-device auth sessions`: backquotes in the usage text became the
  value name. Fixed.
- `version --help` did not list `--output json`.
- `apps/examples/README.md` said `recycle` defaults to `restart_after_session`; `Parse` uses `reuse`.

**Checks.** `npm run verify` in `docs-site/`: build, Pagefind index, then
`scripts/check-site.mjs` on the output. It checks every internal link and anchor, that there is
no placeholder text, that no value that appears only in `console/src/api/mock` is shown, that the
sidebar and the pages match, and that every Model APIs page has the notice. Result:
`✓ 38 pages`. Spot checks against the code: the 60-second grant expiry (`session_grants.go`), the
1 ms–24 h client wait (`app_handshake.go`). Every `semafore.app` URL on the site is in the repo.

**In a browser** (built site): desktop layout, ⌘K search (17 results for "session grant"),
and the Model APIs notice. At 375 px wide, no page scrolls sideways (tables scroll, callouts
stack), and the new Menu button opens and closes the sidebar.

`go test -count=1 ./cmd/sema-app/... ./pkg/appspec/... ./pkg/appapi/...` passes (PostgreSQL
tests skipped; the local database was stopped).

**Not done.** Hosting docs.semafore.app (CloudFront, certificate, DNS in
`infra/terraform/dns/site.tf`) needs the user's approval. CLI error messages do not link to docs
pages yet; per the plan they get links once the site is live. The changelog has no entries:
the repository has no releases yet.

## docs.semafore.app is live (2026-12-16)

Approved by the user. `infra/terraform/dns/docs.tf` gives the docs their own private S3 bucket,
ACM certificate, CloudFront function and distribution, and A/AAAA alias records; `site.tf` (the
landing page and get.semafore.app) is unchanged. The plan was additive only: 14 to add, 0 to
change, 0 to destroy. Applied with the user's `w0-console` sign-in, after confirming it reaches
the account in the existing state. Published with `infra/terraform/dns/deploy-docs.sh`, which
runs `npm ci` and `npm run verify` before the upload.

The docs security headers are the landing page's, plus inline style attributes (syntax
highlighting) and `wasm-unsafe-eval` (Pagefind). Inline scripts stay blocked. Before applying,
the routing function's own code was run against all 39 built pages, and the built site was
served locally with the exact headers: search, highlighting and fonts worked with no console
errors.

Checked live over HTTPS: every page returns 200 (`/`, `/quickstart`, `/cli`, `/sdk/python`,
`/model-apis`, `/app-json/reference`, `/errors`); `/quickstart/` returns 301 to `/quickstart`;
an unknown path returns 404 with the site's 404 page. The CSP, HSTS, `X-Frame-Options: DENY` and
`nosniff` headers are present. Pages are `no-cache`, and hashed assets are cached for a year as
immutable. The search index lists 38 pages. semafore.app and get.semafore.app/install still
return 200.

Note: Terraform's AWS provider does not read `aws login` sessions; the apply exported the
session into that one process with `aws configure export-credentials`.
