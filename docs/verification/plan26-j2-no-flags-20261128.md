# Plan 26 J2: no flags (remembered origin and organization, project spec), local, 2026-11-28

Local build only. No hosted sign-in, cloud or new authorization. It implements
[Plan 26](../plan/26-developer-journey.md) J2: after one sign-in, and inside a project
directory, commands need no `--org`, `--spec`, `--name` or `SEMA_API_URL`.

## What was built (`cmd/sema-app/cli_context.go`)

- **A remembered context per profile.** `auth login` saves the origin and chosen organization to
  `<user config dir>/sema-app/context.json` (`context-<profile>.json` for `SEMA_CLI_PROFILE`;
  `SEMA_CONFIG_DIR` overrides the directory). The file is written atomically with mode 0600 and
  holds only `origin` and `org`. The session token stays in the OS credential store.
- **Choosing the organization at login.** `--org ORG_ID` picks one explicitly. Otherwise login
  picks your only active organization, or keeps your previous choice if it is still active.
  With several organizations it lists them and says `sema-app org use ORG_ID`. With none it says
  `sema-app org create --name NAME`. Archived organizations are never chosen. A requested
  organization you are not an active member of is refused. These messages go to stderr, so
  stdout keeps only results.
- **`sema-app org use ORG_ID`** checks membership and remembers the choice. A signed-in person's
  first `org create` becomes the default when none is remembered. `auth logout` forgets the
  organization and keeps the origin. `whoami` shows the remembered `org`.
- **Resolution order.** Origin: `SEMA_API_URL` → remembered origin → the build's `cliAPIURL`
  (`build_cli_release.py --api-url`). Organization: `--org` → `SEMA_ORG` → the organization
  remembered **for that exact origin**, so a remembered hosted organization never leaks into a
  loopback or other origin.
- **The app spec is the project file**, like `reactor.yaml`. Inside a directory with `app.json`
  (which `sema-app init` writes), `app deploy` takes `--spec` from it. `status`, `logs`,
  `output`, `diagnostics`, `pause`, `resume`, `suspend`, `drain` and `replace` take `--name` from
  it. `deployment`, `session` and `org-secret` take `--app` from it, and `artifact upload/status`
  take the spec or app. `app list` and `app usage` keep their organization-wide meaning. An
  `app.json` without a name is refused rather than ignored.
- **Applied in:** `auth`, `whoami`, `app *`, `org`/`deployment`/`session`/`invite`/`org-key`/
  `org-secret`, `artifact`, `console` and `doctor`. Explicit flags always win. Worker and
  operator commands keep reading `SEMA_API_URL` only.

## Evidence

| Check | Result |
| --- | --- |
| New unit tests: context round trip per profile, 0600 mode and no temp files, corrupt file refused naming its path, non-secret fields only, origin precedence (4 cases), org precedence (5 cases, including another origin and loopback), project spec found/absent/nameless, per-verb defaults (7 cases), login org choice (7 cases against a TLS fake API: single, previous kept, several, none, requested, unknown and archived refused) | pass |
| `TestFlaglessAppCommandsUseProjectAndRememberedOrg`: the real `runClient` path in a project directory with a remembered context sent `GET /v1/orgs/org_remembered/apps/my-app?view=runtime` for `app status` and `PUT /v1/orgs/org_remembered/apps/my-app` for `app deploy`, and explicit `--org/--name` overrode both | pass |
| `go test -race ./cmd/sema-app` (full package, after wiring) | pass, 128.7 s |
| `pytest tools/tests/test_build_cli_release.py` (12 tests, including `--api-url` reaching the linker) | pass |
| Compiled binary with `-X main.cliAPIURL=https://api.example.invalid`, no `SEMA_API_URL`: `console --print` used the baked origin, then the remembered `org_demo`; `help org` lists `use` | pass |
| `TestMain` points `SEMA_CONFIG_DIR` at a temp directory, so no test reads or writes the developer's real context | in place |

## Limits and open items

- Hosted sign-in was not run. `rememberLogin` reads the fresh token from the real OS credential
  store, so the login → remember path and the `org create` default were checked by unit tests of
  their parts, not by a live sign-in. The hosted proof belongs to J8.
- `app delete` still has no organization route in the CLI (only the legacy `/v1/apps` path).
  J3 must add an organization delete with drain and confirmed retirement.
- The new quickstart (J6) has not been written yet, so the current
  [quickstart](../quickstart.md) still shows flags.
