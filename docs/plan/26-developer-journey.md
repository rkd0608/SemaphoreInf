# Plan 26 — MVP readiness, starting with the developer journey (five commands to a live endpoint)

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

The J1–J6 developer flow has local implementation and fixture coverage. The broader MVP
implementation still includes the private-worker path and deployment and recycle improvements.
Environment testing remains pending for the remaining J7 steps, hosted and independent onboarding,
hosted reliability and security, and the real-model acceptance runs.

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
| **M2. Reliability a customer would notice** | Customers feel these first after onboarding. | ~~Killing a worker loses 2 of 32 sessions (R2 and R5).~~ Resolved by the accepted fault interpretation and RS-01 correction. Retain worker-kill regression coverage. Refuse new sessions cleanly under overload instead of degrading live ones. Investigate the 4.5 s device-baseline step. | Plan 18 OPS-05, STAGE-03; [Plan 25](25-production-admission.md) item 2; [Plan 24](24-session-path-and-recycle.md) B2 |
| **M3. Security gaps before real customer code runs** | Real customer code and secrets need these. | Secrets are not stored in KMS yet; the organization key stands in for it. Nebius workers sit on public addresses behind a gateway-only firewall rule, not on a private network. | Plan 18 CORE-02e, CORE-02d |
| **M4. Shorter time to a live endpoint** | Plan 18's "time from container to live endpoint" target is minutes. | Weights upload from the operator's Mac takes about 22 minutes, and deploy-to-ready takes 3–5 minutes. The fix is in-region uploads using copies per placement. | [ADR-112](../adr/0112-placement-artifact-copies.md); Plan 18 PROV-08 |
| **M5. A real-model test** | Synthetic and echo workloads prove the infrastructure, not the product claim. | None of REL-01 to REL-03, or the one-hour REL-05, has run with a real model. | Plan 18 REL-01, REL-02, REL-03, REL-05 |

M1 goes first by the user's decision. M2 runs next and can overlap M1's later steps. M3 must be
closed before any outside customer runs their own code with secrets. M4 and M5 follow. Any
hosted run in any track needs its own frozen plan and approval.

**2026-11-29 (user):** J8 is deferred. M1's local steps stay open (J7 steps 5–8), M2's free items
are built (uncommitted), and work moves to **M3**.

**2026-11-29 planning update.** The user closed the 2-of-32 worker-kill item as an open defect.
The [accepted interpretation and revised RS-01 check](../verification/plan26-m2-worker-kill-analysis-20261129.md)
remain regression coverage for the combined campaign. The next design discussion covers deployment
time, recycle time, and cost per successful session-minute across arbitrary containers. Artifact
inputs must support both public sources and private/local files. The user accepted comparing short,
medium and long session workloads. Recycle improvements must apply across engines and modalities.
The user agreed to delivery, caching, cleanup and warm-capacity tuning first, with checkpoint/reset
research following separately. Measure cost versus waiting before choosing defaults.
[Plan 28](28-deployment-recycle-economics.md) records implementation order and the combined
validation matrix. Exact workloads, duration, rates and the costed campaign freeze remain to be prepared.

### 0.1 Bottlenecks found in the paid runs (review of 2026-11-29)

A review of the recorded paid-run evidence: the R1–R8 staging campaign
([review](../verification/staging-campaign-review-20261125.md)), Plan 23 Phases 1, 2 and 2b
([2b](../verification/bench-phase2b-20261128.md)) and the ~145 entries of the cost ledger
(`docs/verification/gpu-budget.json`). Numbers are from real cloud unless marked local.

**Strong already.** Paired TTFT overhead 0.29 ms p50 / 10 ms p99 (was 61 ms on 2026-11-27);
streaming throughput unchanged (110.9 vs 111.7 tokens/s); 2,400/2,400 churn sessions billed with
no missing or duplicate usage; controller restart 40/40; RDS failover passes since ADR-116;
GPU memory back to idle after every recycle.

Ranked by what a customer would feel:

| # | Bottleneck | Evidence | Track |
| --- | --- | --- | --- |
| B1 | **Time to a live endpoint** | Weights upload from the operator's Mac ~22 min per deploy (a sleeping laptop killed one); deploy to ready 164 s (echo) to 282 s (vLLM); CPU worker to admittable 48–61 s; GPU 108 s (R8), 992 s in R7 with a manual route fix; the 11.5 GB vLLM image works only because it is pre-pulled into the machine image | M4 |
| B2 | **GPU turnover between sessions** | `restart_after_session`: echo 10.5 s (device baseline 4.46 s, app start 4.80 s); vLLM 65 s, of which vLLM start 57 s, so one GPU serves at most ~1 session/min; two unexplained ~2× outliers (112 s, 124 s) | M2 / M4 |
| B3 | **Waiting for capacity on bursts and failures** | Ramp beyond the warm pool: queue 22 s p50 / 30 s p95 (R4 CM-04); worker replacement 80 s after a kill, clients waited up to 49 s; admission is database-bound (~145–170 admissions/s for a limited org; plan 25 D2, D4 and the breaker not built; the 2026-11-29 D3 fixes are local only) | M2 |
| B4 | **Operating the platform is fragile** | Many paid attempts failed before measuring: provider capacity (L40S 0/8, NotEnoughResources), quotas (AWS vCPU, Nebius image count 5), IAM and credential expiry, GPU setup (CDI with userns), SSM agent never online, harness packaging, the operator network's SNI filtering. A customer's scale-up meets the same provider refusals; fallback is proven for CPU (140 s gap), not GPU | M4 / ops |
| B5 | **No long real-model evidence** | Only echo, a 0.5B vLLM and short Moshi runs; REL-01–03 and the one-hour REL-05 not run; the 2 h hosted soak (PL-12) never completed; provider invoices never reconciled, so cost per session-minute is an estimate | M5 |
| B6 | **Blockers before customer code** | Secrets are not KMS-backed and Nebius workers are on public addresses (M3); no hosted onboarding proven, and no person has yet taken `deploy` to a real worker (J7 steps 5–8) | M3 / M1 |

Smaller: 7% of new WebSocket sessions pay a one-time ~30 ms on their first message (Phase 1, not
retested); every HTTP-streaming request is a new admission (~17 ms admission plus fence), which
matters for many short calls.

### 0.2 What to build next, in order (from 0.1)

**2026-11-29 sequence update.** Plan 28 coordinates deployment, recycle and economics work
with the remaining security and admission checks in one paid campaign. Complete the free local
implementation and rehearsal before preparing the concrete paid freeze and estimate.

1. **M3 security** (now): KMS-backed secrets (CORE-02e), private worker networking on Nebius
   (CORE-02d). Required before anyone brings secrets. 2026-11-29: CORE-02e built locally
   ([ADR-119](../adr/0119-kms-envelope-secret-versions.md), accepted 2026-11-29;
   [evidence](../verification/plan26-m3-kms-secrets-20261129.md)); the hosted KMS proof and
   CORE-02d remain. Plan 27 option B and ADR-120 now deliver gateway link addresses with worker
   epoch credentials. The authenticated stack checks and hosted private-worker proof remain open.
   [Worker-link evidence](../verification/adr120-worker-link-core-20261129.md).
2. **M1 local finish:** J7 steps 5–8 by the user. J8 (hosted download origin, staging window,
   real ECR proof) is deferred by the user.
3. **M4 time to live:** in-region uploads (ADR-112) in place of the laptop upload; a registry
   mirror next to workers; a per-step breakdown of deploy-to-ready to cut its 3–5 minutes.
4. **GPU turnover (B2):** cut the device-baseline step using the new per-pass timing; size spare
   warm replicas from recycle time and arrival rate; an opt-in reset cheaper than a full restart;
   explain the 2× outliers.
5. **Capacity resilience (B4):** fall back across GPU type, region and provider on a capacity
   refusal; read provider capacity advice before scale-up; prove it on a GPU run.
6. **Admission hardening (B3, Plan 25):** D2 timeouts, D4 wake-up on events, the circuit
   breaker, then the L2 paid run on a production-class database.
7. **M5 real-model tests:** REL-01–03, REL-05, the 2 h hosted soak, and invoice reconciliation.
8. **Observability:** export per-session hop timings and per-recycle steps by default; many past
   conclusions stayed unverified because the number was not recorded.

Every paid step still needs its own frozen plan and the user's approval.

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
| J8 | **Hosted** (**deferred**, user 2026-11-29) | A public download origin for the installer and binaries, and a staging window where the user runs the quickstart through hosted ingress. Needs explicit approval for the download hosting and the window. | paid, approval |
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
- 2026-11-29: **Decisions (user).** (1) A deleted app's name becomes reusable once the delete
  reports `deleted` (no sessions, workers or platform repository left); usage and audit records
  keep the old app's identity. (2) Developers may mint the same 5-minute, single-app session key
  that `connect` already uses and revokes; no long-lived minting right. (3) ADR-118 storage cap:
  100 GiB per organization by default, raisable per organization by an operator. (4) The console
  test page (J5 second half) is built in the console's existing design, after the user approves a
  mockup; mockup shown 2026-11-29 (`console/src/pages/app/AppTest.tsx`, demo mode, simulated run).
  Also open and free: organization archive must queue its apps' repositories for removal (J3c gap).
- 2026-11-29: **Pending items built locally** ([evidence](../verification/plan26-pending-items-20261129.md)):
  developer try-app keys; the console Test tab (WebSocket, HTTP streaming, WebRTC offer/answer);
  organization archive queues repositories; the 100 GiB registry storage cap (soft, checked at
  credential issue); worker-link command wiring (ADR-120); Plan 25 D2 time limits and the D3
  circuit breaker with gateway flags; deleted-name reuse with an app incarnation ID
  ([ADR-121](../adr/0121-app-incarnation-id.md)). **Held:** `release_residue_mib`, Plan 25 D4. Still needs a person or a paid window: J7 steps 5–8, J8, J9,
  the hosted KMS proof, the RS-01 worker-kill run.
