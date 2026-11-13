# S4.5 GPU fleet run, attempt 2 (final): FAIL in the CPU prewarm, no GPU used (2026-11-08)

- **Plan:** [s45-fleet-plan-20261108b.json](s45-fleet-plan-20261108b.json), `9f91039c…`.
- **Authorization:** `campaign_s45_gpu_fleet_attempt2_authorization` (user: "Yes, fix and run";
  "Approve $21.50"), now **consumed**.
- **This was the last of the two allowed S4.5 attempts. S4.5 stops for a user scope review.**

## What happened

- The launcher claimed the authorization and registered the run's resources. It built the
  control-plane and Moshi images, booted the control plane and created a per-run cache volume.
- The **CPU prewarm sandbox exited with code 1.** That sandbox runs the container's own `uv` sync
  and the Hugging Face weight fetch into the volume.
- By design the launcher **stopped before allocating any GPU**, so phases 1–6 did not run.

## Cause: unknown, and this report does not guess

- **No output was captured.** The launcher recorded the prewarm's exit code but not its
  output.
- **No sandbox listing.** Modal's sandbox listing omits finished sandboxes.
- **No app logs.** The app log stream returned only attempt 1's earlier output.
- **No JSON report.** The launcher also raised before writing one.

These are two launcher defects: missing step-output capture, and no report on failure.
Candidate causes that a capture would distinguish, none confirmed:
- the command itself (`uv run … python -c "import moshi.server; snapshot_download(…)"`);
- the cache environment variables (`UV_PROJECT_ENVIRONMENT` on the volume);
- the volume's write semantics;
- CPU memory while importing torch.

## Cleanup (independently confirmed)

- No running sandboxes remain in the app.
- The `s45-cache-*` volume is deleted.
- `active_resources` is empty.
- **Spend:** no GPU time; about 30 minutes of CPU (image builds, control plane, prewarm). The
  $21.50 reservation is retained; cumulative reservations are **$254.309999**, not billing.

## Where S4.5 stands

**Proven on real Modal:**
- the CPU rehearsal: controller-allocated sandboxes, tunnels, scale-up and down, max replicas,
  delete, exactly-once usage;
- on-demand allocation of a tagged H100 sandbox running the unmodified customer image
  (attempt 1).

**Not proven:** any GPU fleet phase with a real model, and Moshi accepting the Opus fixture.

**Findings:**
1. Images that download dependencies and weights at start-up need a shared cache to scale. That
   is a platform requirement, now designed and implemented, but unproven.
2. Every launcher step needs output capture and a report written on failure.

**Next, for the user to decide (no run is authorized):**
- (a) A scope exception for a third attempt, after adding step-output capture and proving the
  prewarm command on Modal CPU by itself (cheap, about $1).
- (b) Close S4.5 on the CPU-rehearsal evidence plus attempt 1's allocation evidence, and take the
  cache work into the pilot (S5).
- (c) Choose a model image that installs at build time, for the fleet proof.

## CPU launcher correction, 2026-11-11

The launcher now records bounded stdout and stderr for command steps, including both cache
steps, and publishes JSON when a run exits through an exception. The report identifies the
failed step, retains available output, and records cleanup errors separately. A failed evaluation
or unconfirmed cleanup produces a nonzero exit. Known launch credentials are redacted from
captured output. Local tests injected prewarm and cache-check failures, a local command timeout,
and a cache-volume cleanup failure. They verified the report and the resource registry behavior
using fakes. The original prewarm cause remains unknown. S4.5 remains stopped for user scope
review. The prior plans and reservations are unchanged.
