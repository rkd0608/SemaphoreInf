# Plan 21 — The hosted product: CLI first, a live console, a real model on a GPU

Selected by the user on 2026-11-18. Related: [Plan 18](18-platform-blueprint.md) (CLI-03, CLI-08,
CONSOLE-02, INTEL-01, STAGE), [Plan 19](19-web-console.md) (the console),
[Plan 20](20-local-end-to-end.md) (observing the platform end to end).

## Purpose

Make Semaphore feel like a finished product to a customer and in a demo:

> Bring any realtime model as a container. In minutes it is live, it tunes itself, it survives
> failures, and every minute is billed to the cent.

The model for the experience is Modal: the CLI is how you connect and operate, every CLI result
points at its page, and the hosted console shows live what is happening under your account and
lets you act on it. Deploying stays in the CLI.

## Decisions (user, 2026-11-18)

- **A smaller voice model on a cheaper GPU first** (L4 or A10G class). H100s and heavy loads come
  once the platform is certain. This is for proving the platform and the demo; the frozen
  MiniCPM-o H100 qualification profile is unchanged.
- **CLI first, Modal-style.** Sign-in must not depend on a browser callback to the user's own
  machine. The console lives on the API's origin (ADR-096) and is where people watch and act.

## Where we start

- The console already serves apps, deployments and rollback, pause and suspend, logs
  (snapshots), diagnostics, usage, team, keys, audit and settings (Plan 19), now on staging too.
- `sema-app auth login` starts a listener on `127.0.0.1` and waits for the identity provider to
  redirect the browser there. It fails over SSH, in a container or on a remote machine.
- CLI output never links to the console.
- Nothing in the console is live: logs are snapshots; there is no live view of sessions,
  workers or cost.
- The console cannot end a session, replace a worker or manage secrets.
- No GPU worker has run on EC2; no GPU run is authorized.

## Work, in order

Each step gets its ADR, tests first, local verification, and a commit. A box is ticked only
when its acceptance passes.

- [ ] **P21-1 — Sign in through the console** ([ADR-098](../adr/0098-cli-sign-in-through-the-console.md)).
  `sema-app auth login` asks the API for a short code, opens (or prints) the console's approval
  page, and polls until a signed-in person approves it there. No listener on the user's machine.
  The console's own sign-in returns to the page that asked for it. Acceptance: login works with
  no local listener and over a remote shell; the code is single use, expires in 10 minutes, and
  only the approving person's session is issued; a denied or expired code says so; polling
  faster than the interval is slowed; the approval page shows the device label and a warning
  against approving a code you did not request.
  - **Built, local, 2026-11-18.** API, store (migration 0058), console page at
    `/cli/authorize`, sign-in that returns to the page that asked, and the CLI's code flow.
    PostgreSQL tests cover single use, expiry, denial, slow-down, the approver's identity and
    the one-minute grace; the CLI tests cover no browser, denial, expiry, slow-down and a grant
    that points at another origin. Open: one real sign-in through Auth0 in a browser (local
    stack or staging), which ticks this box.
- [ ] **P21-2 — Every CLI result links to its console page.** Deploy → the deployment; status →
  the app; usage → the usage window; a session grant → the app's sessions. `sema-app console`
  opens or prints the dashboard. Acceptance: each command prints exactly one URL on the
  configured origin, and none in `--output json` except as a `console_url` field.
  - **Built, local, 2026-11-18** ([ADR-099](../adr/0099-cli-results-link-to-the-console.md)).
    Every organization command names its page on stderr (`View in the console: …`), or adds
    `console_url` to the JSON reply; nothing on failure, never a credential in the link.
    `sema-app console [--org] [--app] [--print]` prints and opens the page. Tests cover the
    whole command table, both output modes, a refusal and the console command. Open: seeing
    each link land on its page in a real browser, with P21-1's real sign-in.
- [ ] **P21-3 — A live account view.** A permission-filtered event stream from the API (server-
  sent events): sessions starting and ending with their first-output time and latency, workers
  through launching, enrolling, ready and draining, the cold start by step, cost per minute, and
  a live log tail (Plan 18 LOG-02). A "Live" page and live panels on the app page. Acceptance:
  a local load run shows every session and worker change within 2 s, matching the usage export
  and the allocation ledger; a viewer never receives another organization's events.
- [ ] **P21-4 — Operations in the console.** End a session, replace a worker, create and
  disable secrets, with the same permissions, audit and cleanup as the CLI. Deploy stays in
  the CLI.
- [ ] **P21-5 — A real voice model on a GPU.** A GPU worker image, the EC2 G-family path, and
  one short approved run with a smaller open voice model over WebRTC. Needs the AWS "Running
  On-Demand G and VT instances" quota raised (separate from the 8 Standard vCPUs) and a frozen
  run plan, estimate and the user's approval.
- [ ] **P21-6 — The platform finds the model's capacity** (Plan 18 INTEL-01, with the minimal
  INTEL-08 record). Shown in the live view: sessions per GPU found at the latency target, the
  slots it set, cost per session-minute.

## The demo this builds toward

1. Deploy a voice model's container from the CLI; talk to it in the browser; latency on screen.
2. The live view shows the platform finding the model's capacity and setting its slots.
3. With load running, kill a gateway and a worker serving load: new sessions keep landing, the
   replacement starts, nothing is double-billed.
4. Burst from 0 to 50 sessions: each is served or told when capacity comes.
