# R7 fix-attempt 1: worker created, lived 9 minutes, released dead (never_ready)

2026-11-24 America/New_York (Nebius UTC timestamps). Run `s5-20261124-0358-71c3`,
operator-launched from `dist/r7-session-20261124-fix` (bake plan `18e2647277bc456f`, suite
claim consumed; live reservation basis 564.309999 USD, not billed spend). Environment: real
Nebius eu-north1 + real AWS staging control plane. Diagnosis only; no fix applied.

## What this attempt proved

1. The operation-aware-absence fix works in production shape: the worker VM was created and
   never aborted by its own controller (create op `04:22:58.977 -> 04:24:20.178`, instance
   `computeinstance-e00abggydhfhpbqm18`, allocation `...-62d64a6865a5afb2`, public IP
   195.242.29.218, disk attached).
2. The post-fix bake qualified a new image with the fixed agent (`computeimage-e00kmacbv845zv35g5`,
   preflight agent `c406dba1...` on the real device, cleanup verified empty).

## What failed

The agent inside the worker never enrolled a usable replica within the 10-minute provision
grace (workerProvisionGrace default for non-docker providers). The controller released the
allocation as `dead` at 04:33:58.6 — almost exactly 10 minutes after allocation creation —
and the diagnostics label is `never_ready` (release_reason='dead'), which is the honest
dead-start path, NOT the retry7 bug (that produced `exited_before_ready` ~0.4s into the
create; that defect is fixed and the distinction is visible in the evidence).

The worker's boot script is single-shot: hash-verify the baked agent, then
`exec $agent prepared-worker --enroll-self --identity nebius` against the profile's
ControlURL, under `set -eu` with no retry. Either the agent never started or its enroll
attempt failed; the controller journaled nothing we kept.

## Evidence gap (self-inflicted, now fixed)

`--keep-on-failure` did not hold: the suite's workload-failure status is `partial`, and the
gate matched only failed/interrupted/offline, so the environment was torn down and the
controller journal — which records whether the worker ever contacted the enrollment
endpoint and with what refusal — was destroyed. Fixed in `1003e24`: `partial` results are
kept live. The next attempt therefore keeps the controller, its journal, and the worker for
live diagnosis (SSM to the controller host).

Separately: the serial-console evidence path is unusable (this CLI has no
`get-serial-console` subcommand) and controller-created workers carry no SSH key, so the
controller journal is the only in-band enrollment diagnostic; it requires the kept
environment.

## Why this needs the live environment, not more code

This is plausibly the first real Nebius worker enrollment ever attempted (every earlier run
died before this stage: permission wall, then the self-abort). The enrollment path
(worker -> ControlURL over the public internet -> TLS edge -> controller -> identity verify)
has never been exercised against real infrastructure, so a config-level cause (wrong
control_url in the SSM catalog, TLS trust, edge reachability) is as likely as a product
defect. The catalog's actual `control_url` lives in the operator's SSM parameter and was not
captured anywhere in the repo; my shell has no staging AWS credentials to read it
(InvalidClientTokenId). The kept environment answers this definitively in minutes.

## Next attempt (prepared, not launched)

- No new bake: the receipt (agent `c406dba1...`, image `computeimage-e00kmacbv845zv35g5`) is
  reusable; only the suite needs a fresh single-attempt claim.
- `reprepare.sh` re-bases on the live ledger; the suite runs with `--keep-on-failure`
  (now covering `partial`); on failure the controller stays up and the journal answers
  whether the worker contacted enrollment and with what result.
