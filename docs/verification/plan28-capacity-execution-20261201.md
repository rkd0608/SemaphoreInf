# Paired capacity execution and local CPU rehearsal

2026-12-01 ET. `bench-capacity` is registered in the native suite. The freeze
accepts `--capacity-controls` and binds the fixture/control template into the
suite digest. Preflight requires a matching two-worker topology, the pinned
fixture, an explicit clock policy and bounded offered windows. Live invocation
requires `--keep`. The combined Plan 28 dispatcher remains incomplete.

Runtime expands only the declared app, organization, gateway and image identity
fields. Every exact spec/workload file passes the compiled CLI parser before
deployment. The executor checks prior allocation termination, fresh suspension
after each arm, the exact isolated ready-idle floor, native spec digest, app
incarnation and actual allocation placement. Later arms stage while suspended,
resume before artifact preparation, promote and wait for the selected revision's
exact isolated floor. A ready old revision cannot satisfy that wait. Load uses the exact validated bytes.
The frozen native schedule groups arms by floor: all base-floor cohorts precede
extra-floor cohorts. Exact-spec cohorts resume the same prepared revision after
verified release. Only the one-to-two-floor transition stages a new revision,
so rollout can progress within the common two-worker cap. This schedule is
explicit and is not a randomized or counterbalanced performance experiment.
It reserves load-stop, observation-tail and release time inside the run window.

Raw snapshots are saved in compressed per-arm archives with a 128 MiB
uncompressed bound. Compact intermediate clock records and complete boundary
snapshots support the existing readiness join. Failed validation, loading,
sampling, release, usage or clock qualification stops progression. Archive
finalization errors still attempt release. Economic comparisons and full warm-hit
eligibility remain unqualified when their evidence is absent.

## Verified scope

The local/simulated regression selection passed 571 checks with one optional
frozen CLI parser skip. Separately, a compiled native CLI validated all four
exact control files; its 36 loadtest/appspec/command sources matched the earlier
compiled receipt. These checks include the registered handler, freeze binding,
failure cleanup, source file digests and real readiness/comparison functions
applied to simulated native records. They are not four-arm Docker/GPU proof.

The final real local CPU run `20261202-0115-edc1` completed all four arms:
steady/burst at base floor one, then steady/burst at floor two. Its 16 distinct
sessions all returned useful Echo output, matched exactly 16 usage rows, and
had zero unknown generation-readiness classifications. Both waiting pairs
qualified with the same app incarnation, accepted artifact and `aws-sim`
placement; all four releases were verified. Raw snapshot archive hashes were
read back. All 2,333 source identities matched before/after. Every owned
process, Docker container, volume, network, native PostgreSQL instance and
MinIO image mount was verified empty; the registration settled.

This is a four-session-per-arm harness/lifecycle rehearsal. The floor-grouped
order is not counterbalanced, local worker prices are simulated, and no actual
GPU lifecycle inventory or complete costs were collected. Economic comparisons
and full warm eligibility remain unqualified. It does not establish hosted
performance or a production warm-floor default.

Real local attempts are retained:

- `20261201-2059-cc40`: failed artifact upload before deployment. The complete
  API error reports S3 HTTP 507 `XMinioStorageFull`. Cleanup verified empty;
  all 2,333 source identities matched.
- `20261201-2113-b2d3`: private disk image creation failed before stack startup
  because the helper used an invalid image type. Installed CLI help supplied
  the correction. Cleanup verified empty.
- `20261201-2113-7bcc`: MinIO rejected the helper's symlink backend path before
  sign-in or deployment. A real directory inside the image resolved startup.
  The owned empty image was removed after verifying it was detached; logs,
  result and source evidence remain.
- `20261201-2115-56c4`: the first CPU arm served four sessions, reconciled usage
  and verified release. The next arm exposed a harness error expecting ledger
  state `released`; the runtime's completed allocations were `terminated`.
  The guard now recognizes the native terminal states and rechecks current
  app release. Regression tests cover the correction. All source identities
  matched and cleanup verified empty.
- `20261201-2119-d207`: four successful sessions and verified release, but the
  declared 100 ppm clock model produced contradictory bounds. All readiness
  classifications stayed unknown and the arm failed qualification.
- `20261201-2124-24b5`: a fresh 1,000 ppm attempt still encountered an abrupt
  relative clock-offset change of about 100 ms. The failed result is retained;
  no further drift-budget inflation was used.
- `20261201-2129-b33e`: private native PostgreSQL 17 shared the client's host
  clock; four sessions and usage reconciled. Diagnostic replay joins one
  generation ready before request and three after, with no unknowns at 100 ppm.
  Docker then stopped, as reported by the user and confirmed by all owned
  containers exiting together. The edge became unreachable. The run was
  interrupted, its edge briefly restored for cleanup, and every owned process,
  container, volume, network, native database and disk-image mount was verified
  stopped. The job settled and all 2,333 source hashes matched. This is an
  interrupted run, not completed four-arm qualification.

- `20261202-0054-9625`: first arm passed; preparing the second staged revision
  returned 404 because the native preparation-job query excludes suspended apps.
  Resume now precedes preparation; artifact-backed regression tests cover the order.
- `20261202-0059-4df5`: normal host storage again caused MinIO HTTP 507 before
  deployment. The next attempt returned to private disk-image storage.
- `20261202-0101-4728`: two arms served eight sessions with exact usage and
  verified release. All eight readiness joins were classified. The pair failed
  fairness because the two arms used different local simulated placements.
  The third arm correctly refused a snapshot containing live old-revision
  replicas. The native driver now waits for rollout convergence rather than
  accepting the app's aggregate slot count. The next local supervisor uses one
  selected simulated placement. Cleanup verified empty and all 2,333 sources matched.
- `20261202-0108-2f5f`: the single-profile controller uses the base cluster ID,
  while the local fleet ledger reader expects placement-suffixed IDs. The
  inventory guard refused before load; cleanup verified empty and all 2,333
  sources matched. The next supervisor retains fleet mode and makes the second
  local provider refuse creates, constraining served placements without changing
  controller semantics or weakening inventory checks.

- `20261202-0110-41fd`: steady pair passed waiting comparison with eight
  successful sessions, exact usage and no unknown readiness. The third arm
  could not start its candidate because resuming the previous two-worker floor
  filled the selected placement's two slots. The attempt was interrupted and
  fully cleaned, all 2,333 sources matched. Native preflight now requires a
  frozen floor-grouped schedule; identical specs resume the prepared revision.
  Regression checks cover byte-identical controls and native revision reuse.

Results live under `dist/localstack/runs/<run-id>/result.json`; per-arm data
is beneath `bench-capacity/capacity-arms`. Native control validation and
regression logs are in `/private/tmp/p28-q009-20261201/`. Supervisors and
lossless backend image archives are in the private `sema-p28-capacity-*`
scratch directories. The source/receipt hash index is the companion JSON.

## Local environment and cloud alternative

Previously authorized APFS consolidation preserved all artifact bytes and
metadata, recovering a measured 0.92 GiB. Audit:
`disk-prune-cow-20261201.json`. A bounded private 1 GiB image provided MinIO
scratch without disabling its storage guard. Completed images were detached
and losslessly compressed with hash verification to preserve their exact bytes.

The user asked about moving CPU validation to a cloud machine after Docker
stopped. Saved-environment discovery returned a runnable Default cloud
configuration with no configured repository. This chat has Mac execution tools;
no cloud shell or environment-status tool is attached. Actual cloud Docker,
host networking, disk, ports and repository access remain unverified. The cloud
runtime skill lists reserved ports overlapping this harness's 8080–8082, and
the Mac paths and local credential helper require adaptation. Do not create
another chat or copy credentials as an inferred consequence of this question.

No paid AWS/Nebius resources were launched. Four-arm local CPU execution passes;
combined hosted dispatch, independent retained inventory, exact source review,
fresh worker bake and approved paid freeze remain open.

The user subsequently instructed: do not run on cloud; continue on the localstack.
No cloud machine or new chat was started. This supersedes the cloud alternative.
