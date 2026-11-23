# R7 retry4 continuation preparation

2026-11-23: user authorized the fix and preparation of the same operator command.
No paid stage was launched during preparation.

The capacity catalog now accepts `m5.xlarge` with 4 default vCPUs, matching
[AWS specifications](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html).
The launcher's exact topology needs 22 Standard vCPUs within its configured 32.
The service type applies to API, controller, analytics and both gateways, as in
the existing packet; relay and builder remain `t2.small`.

The launcher shares one capacity-options dictionary between its offline check
and final freeze. Capacity resolution now precedes all paid work. A regression
checks the selected topology and rejection below its 22-vCPU requirement.

The original claimed `image-plan.json` and successful bake receipts are preserved.
`dist/r7-session-20261123-retry4/continuation-plan.json` pins current sources plus
the original plan, result and preflight. It is used for continuation validation;
the launcher requires the existing bake and cannot create another bake. It checks
the receipt's original plan digest, successful status/cleanup, image identity,
agent/profile hashes and unchanged baked runtime inputs before proceeding.
The operator approves only the separate $20 suite at its live reservation basis.

Verification:

- Offline operator `--check`: pass, original bake reused, new bake $0, suite $20.
- Full `freeze()` and its final `validate()` with exact launcher options and real
  pinned release assets: pass using simulated AWS discovery and a stubbed Nebius
  discovery boundary. No provider calls or real capacity/credential verification.
- Focused capacity, staging and authorization tests: 40 passed, 1 skipped.
- Ruff and Git whitespace checks: pass.

The readiness summary is `dist/r7-session-20261123-retry4/continuation-readiness.json`.
Reservations remain $444.309999; no suite claim was consumed by these checks.
Real GPU-01..04 and STT/LLM qualification still depend on the operator run.

Run from the repository root, keeping the command on one line:

```sh
bash dist/r7-session-20261123-retry4/launch-full-r7.sh --run --approve-costs
```

The launcher checks the current operator IPv4 and authenticated provider inputs
at execution. It retains one-suite-attempt guards and cleanup on suite failure.
