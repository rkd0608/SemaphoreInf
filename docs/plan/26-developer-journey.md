# Plan 26 — MVP readiness, starting with the developer journey (five commands to a live endpoint)

Status: **accepted direction** (user, 2026-11-28: "developer journey first", "make it simple and
easy to use like how [Modal and Reactor] do"). Items are built in the order below. Free local work
comes first. Anything hosted or public (download URL, staging window) needs its own approval.

It closes the gaps behind Plan 18 CLI-03, CLI-04, CLI-05, CLI-07, CLI-08, REL-06 and BASE-04.
The user acts as a **stand-in tester**. That run finds rough edges but is not independent
evidence, so BASE-04 and REL-06 stay open until someone who did not build the platform runs it.

## 0. MVP readiness and the order of work

Assessment agreed with the user, 2026-11-28. **It is a strong core, not yet an MVP.** The hard
parts work on real cloud:

- Admission and session pinning
- Exactly-once usage
- Recycle with a GPU memory check
- Multi-cloud fallback
- Recovery after a database failover
- Almost no added latency (Plan 23 Phase 2b: paired TTFT overhead p50 0.29 ms)

What is missing is the product around it:

- A CLI customers can install
- Proven hosted sign-in
- An unaided onboarding run

Work in this order. Track M1 is this plan. The others keep their home plans and are listed here
so the MVP has one ordered list.

| Track | Why | Open items | Home |
| --- | --- | --- | --- |
| **M1. One outside developer through the whole product** | Until this works, nobody can use the platform. CLI binaries are not published, hosted sign-in has not been proven with a real browser, and nobody outside the project has gone install → deploy → connect → roll back → delete on their own. | J1–J9 below | Plan 18 CLI-03, CLI-08, REL-06, BASE-04 |
| **M2. Reliability a customer would notice** | Customers feel these first after onboarding. | Killing a worker loses 2 of 32 sessions (R2 and R5). Refuse new sessions cleanly under overload instead of degrading live ones. Fix the 4.5 s recycle regression in the device-baseline step. | Plan 18 OPS-05, STAGE-03; [Plan 25](25-production-admission.md) item 2; [Plan 24](24-session-path-and-recycle.md) B2 |
| **M3. Security gaps before real customer code runs** | Real customer code and secrets need these. | Secrets are not stored in KMS yet; the organization key stands in for it. Nebius workers sit on public addresses behind a gateway-only firewall rule, not on a private network. | Plan 18 CORE-02e, CORE-02d |
| **M4. Shorter time to a live endpoint** | Plan 18's "time from container to live endpoint" target is minutes. | Weights upload from the operator's Mac takes about 22 minutes, and deploy-to-ready takes 3–5 minutes. The fix is in-region uploads using copies per placement. | [ADR-112](../adr/0112-placement-artifact-copies.md); Plan 18 PROV-08 |
| **M5. A real-model test** | Synthetic and echo workloads prove the infrastructure, not the product claim. | None of REL-01 to REL-03, or the one-hour REL-05, has run with a real model. | Plan 18 REL-01, REL-02, REL-03, REL-05 |

M1 goes first by the user's decision. M2 runs next and can overlap M1's later steps. M3 must be
closed before any outside customer runs their own code with secrets. M4 and M5 follow. Any
hosted run in any track needs its own frozen plan and approval.

## 1. What good looks like

Reactor and Modal, read 2026-11-28 ([Reactor install](https://docs.reactor.inc/deploy/platform/installation),
[auth](https://docs.reactor.inc/deploy/platform/authentication),
[quickstart](https://docs.reactor.inc/deploy/development/quickstart),
[Modal guide](https://modal.com/docs/guide)), share five choices:

- One install line. Reactor uses `curl -fsSL https://reactor.inc/install | bash`, which detects
  OS and architecture, verifies the release checksum, installs to `~/.local/bin` and adds it to
  `PATH` (with opt-outs). `reactor upgrade` updates in place.
- Browser sign-in with a matching confirmation code. The key goes to the OS keychain, and CI uses
  an API key in an environment variable.
- A tiny starter that works the first time, created by `init`.
- One `deploy` that does everything (build, weights, create the project on first deploy, wait for
  rollout) and needs no registry or flags from the developer.
- Short operating verbs: `logs --follow`, `status`, `rollback`, `scale/stop`.

## 2. Today versus the target

Today a developer runs about a dozen steps: install by hand, `auth login`, `init`, `validate`,
`app run`, `app test`, `image build`, `image publish` to **their own registry**,
`artifact upload`, `app deploy --org … --spec …`, `deployment wait`, `app status --org …`, then
mint a session grant and connect. The [quickstart](../quickstart.md) dates from 2026-11-16 and
still describes the older tenant-key flow.

Target:

```bash
curl -fsSL https://<download-origin>/install | bash
sema-app auth login
sema-app init my-app
sema-app run
sema-app deploy
```

After that: `sema-app logs --follow`, `status`, `rollback`, `stop`, `delete`, and
`sema-app connect` to try the live endpoint. Every existing command keeps working. The new
verbs are shortcuts over them.

## 3. Work items (in order)

| # | Item | What done looks like | Cost |
| --- | --- | --- | --- |
| J1 | **Installer and upgrade** | `install.sh` detects darwin/linux and amd64/arm64, resolves `latest` (or `SEMA_VERSION`), downloads the binary and `SHA256SUMS`, refuses on mismatch, installs to `~/.local/bin` (`SEMA_INSTALL_DIR`), adds it to the shell startup file unless `SEMA_NO_MODIFY_PATH=1`, and prints the next command. `sema-app upgrade [--check] [--version v]` replaces its own binary atomically after the same check. `build_cli_release.py` writes the `latest` pointer and the script. Tested against a local file/HTTP origin on macOS and Linux containers. | free |
| J2 | **No flags** | `auth login` picks or asks for the organization and remembers it per profile. A small project file written by `init` remembers the app name and spec, so `--org`, `--spec` and `--name` become optional everywhere. | free |
| J3 | **One `deploy`** (split 2026-11-28: **J3a** the CLI flow over today's build, publish, upload and deploy; **J3b** a platform-run registry with a short-lived push credential from the API, so no registry setup; **J3c** an organization `app delete` with drain and confirmed retirement) | Builds the image locally, pushes to a registry the platform runs using a short-lived push credential minted by the API (no customer registry), uploads `./weights` if present (reused when unchanged), stages and promotes, waits, and prints the endpoint and a ready-to-run `connect` line. Ctrl-C leaves the operation running and resumable by ID. A failure says which step and what to fix. | free locally; hosted needs the managed registry |
| J4 | **Starters** | `init` offers `echo` (CPU, WebSocket) and `llm` (GPU, vLLM over HTTP streaming). Moving from CPU to GPU is one flag (`--gpu L40S`). Video and world-model starters follow, keeping the platform modality-agnostic. | free |
| J5 | **`connect` and a test page** | `sema-app connect` mints a grant and opens a session for any transport, and prints first-output timing. A console page offers the same for a browser. | free |
| J6 | **Quickstart as a test** | A new quickstart for the J1–J5 journey, plus a test that runs its commands literally against the local stack ([Plan 20](20-local-end-to-end.md)) so it cannot drift again. | free |
| J7 | **Stand-in rehearsal (local)** | The user follows only the quickstart against the local stack. Every hesitation is recorded and fixed. | free |
| J8 | **Hosted** | A public download origin for the installer and binaries, and a staging window where the user runs the quickstart through hosted ingress. Needs explicit approval for the download hosting and the window. | paid, approval |
| J9 | **Independent tester** | Someone who did not build the platform runs J8 unaided. Closes CLI-08, REL-06 and the CPU part of BASE-04. | paid, approval |

## 4. Decisions and limits

- **Download origin.** Not chosen. J1 bakes a configurable default (`SEMA_DOWNLOAD_URL`
  overrides it), so the origin can be decided at J8 without rebuilding the script's logic.
- **Checksums are integrity, not authenticity.** A checksum served from the same origin as the
  binary catches corruption but not a compromised origin. Release signing (for example minisign
  or Sigstore) comes before a public launch.
- **`curl | bash`.** We follow the industry pattern and also document the two-step form
  (download, read, run) and the checksum-only manual install.
- **Local build first.** J3 builds with local BuildKit. Remote builds (Plan 18 BUILD-01) come
  later, as Reactor's do today.
- **Uploads from the developer's machine** stay as they are for the first pass. In-region copies
  per placement follow ADR-112.

## 5. Status

- 2026-11-28: plan written.
- 2026-11-28: **J1 built and verified locally.** `tools/install.sh`, `sema-app upgrade` and
  `build_cli_release.py --download-url/--latest`; macOS arm64 and Linux arm64 end to end against a
  loopback origin. No public origin yet (J8). [Evidence](../verification/plan26-j1-installer-20261128.md)
- 2026-11-28: **J2 built and verified locally.** Login remembers the origin and organization per
  profile (`org use` to switch), and the project's `app.json` supplies `--spec`, `--name` and
  `--app`. Explicit flags still win. Hosted sign-in not yet exercised.
  [Evidence](../verification/plan26-j2-no-flags-20261128.md)
- 2026-11-28: **J3a built and verified locally.** `sema-app deploy` checks the project, builds
  and pins the image when a registry is set, uploads declared weights (reused when unchanged),
  deploys, and waits until live, printing each phase once. Ctrl-C and the timeout leave it
  running. Checked with fake steps and against the real API and PostgreSQL; reaching live with a
  real worker is left to J7. [Evidence](../verification/plan26-j3a-deploy-20261128.md)
- 2026-11-28: **J3b designed** in [ADR-118](../adr/0118-platform-registry-push.md) (proposed). It
  adds one ECR repository per organization app, a 15-minute session-scoped push credential from
  the API, a refusal of another organization's repository at deploy, and the CLI pushing in
  memory with no Docker config. Workers and the Nebius mirror are unchanged. The hosted proof needs
  an approved staging window. Unverified: whether an ECR token outlives its shorter session.
- 2026-11-28: ADR-118 accepted by the user. **J3b built and verified locally.** A project with a
  `Dockerfile` now builds into the platform registry by default with an in-memory push
  credential (`--registry` and `--no-build` remain). Another organization's platform image is
  refused at deploy. Checked with a real BuildKit build and push into a password-protected
  registry, the API and PostgreSQL. The ECR half is tested against fakes; the AWS proof waits for
  J8. [Evidence](../verification/plan26-j3b-platform-registry-20261128.md)
- 2026-11-28: **J3c built and verified locally.** `sema-app app delete` (no flags in a project)
  suspends admission, waits for live sessions and worker stops, and reports `deleted` only once
  nothing of the app remains. The sweeper then removes the app's platform repository, retrying on
  failure. Owners and admins only. Verified on PostgreSQL with a real gateway and worker
  directory. One pre-existing appdir failure (`TestPgQuotaWaitsAreAdmittedInArrivalOrder`, also on
  `e75c4fc`) is logged for M2. [Evidence](../verification/plan26-j3c-app-delete-20261128.md)
- 2026-11-28: **J4 built and verified locally.** `sema-app init` offers `echo` (now runs
  `/app/server.py` from its image) and `llm` (vLLM, HTTP streaming, GPU), and `--gpu TYPE` moves
  an app to a GPU. `sema-app run` builds the project and serves it locally with its own dev
  tokens. `deploy` pins the weights manifest from `./weights`. Checked with a real build, run,
  client pass and an edit that changed the result. The llm starter waits for a GPU window.
  [Evidence](../verification/plan26-j4-starters-20261128.md)
- 2026-11-28: **J5 (CLI) built and verified locally.** `sema-app connect` tries the deployed
  app once over WebSocket or HTTP streaming, prints the reply and the grant, first-output and
  total timings, and gets its grant through a 5-minute app session key that it revokes. Verified
  through a real gateway on PostgreSQL. The console test page (WebRTC) is not built.
  [Evidence](../verification/plan26-j5-connect-20261128.md)
- 2026-11-28: J1–J5 committed as `e707a74`.
- 2026-11-28: **J6 built and verified locally.** The rewritten [quickstart](../quickstart.md)
  is now a test: a drift guard fails on any uncovered or missing command, and an end-to-end test
  runs all 15 documented commands in order as an installed CLI against the real API,
  PostgreSQL, platform registry and gateway, with a stand-in worker. It found and fixed a delete
  wait that depended on the API sweep. [Evidence](../verification/plan26-j6-quickstart-20261128.md)
- 2026-11-29: **J7 prepared.** `stack.py rehearse` adds the platform registry, a local download
  origin and a `rehearsal.env` for the person's terminal. The agent's stand-in walk through
  install, `doctor`, `init`, `run` and `./client.sh` found one rough edge, fixed: `sema-app run`
  failed when port 8080 was taken; it now moves to a free port and `./client.sh` follows it.
  [Evidence](../verification/plan26-j7-prep-20261129.md)
- Next: J7, the user runs `stack.py rehearse` and follows only the quickstart, signing in with
  Auth0 (steps 2 and 5 to 8 are not yet exercised by a person).
