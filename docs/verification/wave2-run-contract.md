# Wave-2 production qualification and thesis test contract

Prepared 2026-11-04. This defines prospective acceptance, not results or permission to run.

Current prerequisite correction: the pinned engine can emit session.closed after failed resource
cleanup. The [experimental release extension](engine-release-extension.md) requires explicit successful
reclamation; no candidate image has been built yet. All current paid GPU modes are therefore blocked
before reservation, including the optional baseline described below. A new budget alone cannot unlock it.

## What a successful full Wave-2 qualification would establish

For one exact model/engine/deployment revision, hardware class, workload and supported transport:

| Required proof | Pass evidence | Current position |
|---|---|---|
| Integrated serving | Authenticated create -> Postgres reservation/lease -> separate supervised real runner -> real model -> client audio -> confirmed native close/release | Components pass locally; real production CP/profile integration and GPU end-to-end run missing |
| Persistent stability | One native session active for >=3,600 seconds with recurring useful output, paced input, no hidden restart, stable memory and complete telemetry | Last GPU attempt stopped at 1,383 seconds; full hour unpassed |
| Ownership/fencing | Expiry, authority loss and takeover prevent stale execution/output and false usage/capacity release | Local evidence; exercise actual deployment on GPU |
| Resident continuity | Reconnect preserves the supported state without loading a new model; emitted/unheard output handled according to the claimed guarantee | Partial GPU resident/public-history evidence; integrated replay and private-context proof missing |
| Durable state recovery | Actual all-stage state export/import around an acknowledged barrier, encrypted publication, verified restore after worker loss; corruption/schema/old-owner failures explicit | Storage passes locally; real engine export/import/quiesce unsupported |
| Reversible backpressure | Real supported pause/resume preserves continuation and quality at the declared safe boundary | Current pinned binding unsupported |
| Resource accounting | Measured deployment/session memory and lifecycle costs at declared workload drivers; native close permits safe reuse | Whole-device observations only; no qualified session allocator profile; native close now locally implemented |
| Production operations | Required tenant identity, configured/qualified profiles, cloud storage/KMS policy, deployment/discovery, supported transport and fault checks | Open; planned WebRTC/provider requirements are not silently waived |

A pass is bounded evidence for that configuration and tested faults. It is not proof that every model,
provider, workload or production failure is solved. Unsupported operations must fail honestly; they
cannot be marked passed because a different operation, fixture or shorter run succeeded.

## What the current GPU baseline could establish

The prepared baseline is pinned MiniCPM-o 4.5 on one H100, public stored-item heard-prefix checks,
one continuous 60-minute native session, GPU/host memory and cadence observations, and confirmed native
session release. The probe uses a simulated player and mocked lease authority, separately from the
production Go control plane. It does **not** pass integrated production ownership or full Wave 2.

Current preset bounds: input gap <=2.5 seconds, recurring output gap <=90 seconds, device-memory
samples <=10 seconds apart, <=2 GiB observed growth after a 300-second warmup, no near-limit host RAM.
These are baseline stability bounds for a paced speech/silence workload. They are not a customer
interactive-latency SLO, an acoustic quality score, or a per-session allocator measurement. A successful
run must preserve the same native session identity and record the actual wall-clock duration.

Engine image/commit, model revision and public stimulus digest are pinned in infra/validation/pins.json.
Every report must match the current invocation, source bundle, hardware and workload. Preserve failure
status and cgroup/engine diagnostics; no stale report, inferred OOM, stitched sessions or silent retries.
The previous provider shutdown cause is still unresolved and cannot be declared fixed by local tests.

## How this relates to the company thesis

Wave 2 tests the technical prerequisite: reliable stateful serving and the supported continuity contract.
It does **not** establish better density, margins, product-market fit or willingness to pay.

The adopted Gate-B experiment requires **>=25% more successful session-minutes per GPU-hour than both
dedicated execution and naive packing**, using the same model/weights, hardware, workload distribution,
quality evaluator and latency/cadence SLO. Count failed/degraded minutes and direct infrastructure cost,
including headroom, CPU, network, storage and recovery. Report absolute baselines and variance, not just
a favorable ratio. A single-session benchmark cannot provide that comparison.

Only attempt a 1/2/4/... concurrency curve after engine capabilities and measured profiles permit it.
The current binding remains dedicated/non-packable; starting two unsupported sessions would not be
evidence for safe packing. Second-model portability and paid pilot demand are Gates D/E, separate proofs.

## Bounded next baseline plan, if explicitly chosen

The [offline preview](gpu-next-baseline-plan.json) reserves a conservative **$9.833333** for one attempt:
CPU preparation <=20 minutes at $1.50/hour plus one H100 container <=80 minutes at $7/hour including
its CPU/RAM envelope. No retries, scaling or automatic follow-up. These envelopes exceed the current
published rates for the configured 4 physical CPU cores/32 GiB plus H100, checked on 2026-11-04.
[Modal pricing](https://modal.com/pricing). Build/storage/egress charges and actual invoices are not
established by the reservation ledger.

The preview uses a hypothetical $39.20 cumulative ceiling. **It does not increase the recorded $29.20
approval or create a reservation.** Existing reservations are approximately $28.67; they are not actual
billed spend. A new baseline needs explicit approval of up to $10 additional compute. A full-seal run
remains blocked regardless of a larger allowance until real state contracts and GPU probes exist.

Recommendation: finish the missing real integration/contracts before paying for a full-seal attempt.
A baseline retry is optional, useful only if the goal is to close the narrower one-hour stability and
native-close evidence gaps now. It must never be described as proving the full platform or Gate B.
