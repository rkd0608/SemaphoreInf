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
passes alone with `-race` and fails only under full-package race load (round 1 waits for the
`restart_after_session` replica). It calls no changed code.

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
load flake. `TestPgDeployUploadsWeightsAndDeploysFromTheProject` exercised the real upload
report path.

Not yet styled: remote build deploy (`--remote-build`), `run`, `init`, and the other screens
(phase 4). The API additions are phase 3.
