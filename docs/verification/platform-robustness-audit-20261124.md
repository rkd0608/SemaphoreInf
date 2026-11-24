# Platform robustness audit: why first contacts keep failing, and what closes the class

2026-11-24. Synthesis of three read-only consultations (customer-seam map, operational
fragility map, proposer ranking) plus today's six-failure ledger. The user's question:
"if we keep fixing one error after another, what if tomorrow our first customer brings
something and our platform completely falls?"

## The honest answer

The platform's **single-component discipline is strong**: epoch-fenced readiness, exactly-once
usage with reconciliation, bounded everything (timeouts, retries, backoffs, dead-start halts),
reconciliation with quarantine, race-tested core. What is fragile is **structural, not sloppy**:

1. **Real-infrastructure seams are qualified only on first contact.** The shared conformance
   fixture makes workers immediately visible and models away provider visibility lag, real
   DNS/TLS, security groups and provider consoles
   (pkg/provider/internal/conformance/machine.go:17-28). Every failure this week was the first
   real exercise of exactly such a seam.
2. **When a seam fails, diagnostics are often unreachable post-mortem.** One-shot `set -eu`
   cloud-init with no retry and no worker-side shipped logs; serial console fake-tested only;
   controller journal destroyed by teardown (and once by a gate bug).
3. **The operator tooling is a hand-maintained consistency pile.** One R7 launch requires at
   least 11 mutually consistent local state/pin points plus external credentials, an SSM
   catalog, a launch key, OIDC identity and a current /32. Drift is usually refused — but the
   refusals themselves burned hours, and uncovered drift would be silent misconfiguration or
   billing exposure.

## The six-failure ledger, mapped

| # | Failure | Seam | Coverage before it happened | Diagnosable after? |
|---|---|---|---|---|
| 1 | Nebius PermissionDenied on VM-with-SA | IAM grant model | never real-tested | yes (audit) |
| 2 | Controller aborted its own in-flight create | provider create visibility vs reconcile grace | conformance fixture models instant visibility | yes (operation record) |
| 3 | Tenant image-count quota at snapshot | provider quota lifecycle | never checked pre-bake | yes (error) |
| 4 | Worker never enrolled in 10-min grace (`never_ready`) | worker -> ControlURL -> TLS edge -> controller | **never exercised on real infra at all** | **no** — journal destroyed (keep-gate bug), no worker logs, no serial console |
| 5 | Operator tooling: basis drift, stale work dirs, missing session files, watcher plan-hash coupling | run-bundle consistency | hand-maintained | yes (refusals, after human time) |
| 6 | `--keep-on-failure` missed `partial`; journal destroyed | operator gate semantics | not covered by tests | no |

Failure 4 is the dangerous one: an unexplained silent death at the exact seam a customer's
first workload travels, with the least evidence and the longest blast radius (capacity
starvation until a human intervenes).

## The three hardening programs (proposer-ranked, my synthesis)

### Program A — Real-infrastructure qualification ladder (rank 1; catches today's #1-#4)

Zero-cost read-only preflight (IAM shape, image-count headroom, control_url reachability,
capacity) + a tightly bounded real worker canary (≤$0.10 target, ~$0.07 observed) that
exercises create -> reconcile -> enroll -> heartbeat through the actual controller path, and
a pre-release customer journey (deploy -> session -> recycle -> usage -> teardown) as a
release gate. Machine-readable `seam-probe.json`; missing observations fail closed.

- Catches: silent first contact with changed IAM/quota/networking/enrollment.
- Still slips: provider drift *after* the probe window; transient failures outside it.
- Phase: first complete the pending kept-environment enrollment diagnosis (its evidence
  defines the canary), then land the read-only checks before any new paid attempt.
- Cost: 4-6 engineer-days + user-approved probe runs.

### Program B — Worker boot/enrollment diagnosability by construction (rank 2; makes #4-class failures explainable)

Bounded exponential retry for transient enrollment failures with distinct terminal
auth/identity errors; a redacted, structured boot-stage journal (agent verify, DNS, TLS,
claim, challenge, join, heartbeat) persisted through a provider-readable evidence path
(verified serial console via SDK, or a narrowly scoped expiring diagnostic upload), plus the
matching controller-side refusal identifiers. Never log enrollment credentials.

- Catches: the "unexplained single-shot boot death" class permanently.
- Still slips: a worker that can reach neither the controller nor the evidence channel.
- Phase: verify a real evidence-retrieval path first (the CLI serial-console gap), land
  locally, then the next paid attempt proves it.
- Cost: 3-5 engineer-days.

### Program C — Generated, self-validating run bundles (rank 3; eliminates the #5-#6 class)

Generalize reprepare.sh into one run-bundle generator: basis, pins, work dirs, watcher rules
and keep/teardown semantics derived from one source of truth; `--check` verifies ledger basis,
required files, work-dir ownership and watcher receipt matching before any cloud call; every
outcome state (including `partial`) tested.

- Catches: internally inconsistent packets, destroyed diagnostics, watcher silent-waiting.
- Still slips: a self-consistent packet encoding a bad assumption; provider-side changes.
- Phase: implement after the enrollment evidence is captured (use that run's bundle as the
  fixture); keep separate from the enrollment root cause.
- Cost: 2-3 engineer-days, no cloud spend.

## What this means for the first customer

With Programs A-C, the failure history would have been: #1 caught by a read-only IAM probe
before any paid run; #2 caught by the canary exercising reconcile; #3 caught by the quota
headroom check; #4 diagnosed from the boot journal in minutes instead of remaining a mystery;
#5/#6 prevented by generated bundles. Without them, tomorrow's first customer still travels
the least-proven seam (provider launch -> cloud-init -> enrollment -> readiness) with the
least evidence when it fails.

The immediate path is unchanged and cheap: the pending R7 attempt reuses the qualified bake
receipt (no new bake), runs with `--keep-on-failure` (now covering `partial`), and its kept
environment provides the enrollment-journal evidence that Program B's design needs.
