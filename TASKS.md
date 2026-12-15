# TASKS.md — agent board (waves per docs/plan/08-agent-workforce.md)

Use the [master platform blueprint](docs/plan/18-platform-blueprint.md) for current build order
and acceptance evidence. This board retains historical task and campaign records.

2026-12-15: [Cold-start product target and first implementation](docs/verification/coldstart-readiness-20261215.md).

- [x] Implement generic optional app warm-up before readiness, with failure cleanup and independent timing; CPU/runtime/real PostgreSQL and retained-host Linux checks pass.
- [ ] Wire one production retained-host bootstrap and independent enrollment observer; qualify its selected GPU/payload/restart path.
- [ ] Prove bounded, authorized local image/weight reuse; prepare the existing snapshot feasibility spike.
- [ ] Measure matched useful-output startup and full physical cost before making a profile-specific customer promise.

2026-12-14: [Measured customer win, with Reality Quest](docs/plan/customer-win-20261214.md).

- [x] Bound the next work to a matched through-Semafore TTS comparison and Reality Quest application acceptance, with complete useful-output/cost metrics.
- [x] Close the selected local admission checks (Go/function profiles, C2/L1, isolated Linux F4 plus observed timeout correction); hosted gates remain open.
- [x] Verify safe engine refusal mapping, explicit Model API streaming, and zero-charge settlement on refusal.
- [x] Verify current Reality Quest package pins, manifests, request contracts and full three-service model footprint.
- [ ] Prepare exact component/game images and run inputs for source, configuration and full cost review.
- [ ] Run only after fresh exact paid approval; claim an advantage only at matched quality, latency, failures and total cost.

2026-12-14: [Plan31 M3 warm-host comparison](docs/plan/31-scale-and-robustness.md#early-warm-host-comparison-user-decision-december14)
is brought forward before the snapshot verdict, using the existing Plan35 host boundary.

- [x] Record the user's ordering decision, comparison controls and existing local proof limits.
- [x] Run the selected local Linux API/client/manager/runtime two-allocation rehearsal with actual cleanup evidence ([CPU result and limits](docs/verification/warm-host-linux-20261214.md)); GPU/provider/payload isolation gates remain open.
- [ ] Wire one qualified provider host bootstrap/independent enrollment observer into API startup; keep unsupported profiles disabled.
- [ ] Prepare and qualify the same-hardware fresh-VM/warm-host comparison with useful output, cache-state and idle-cost receipts. Paid execution requires fresh exact approval.

2026-12-03 planning direction is recorded in
[Plan 29](docs/plan/29-managed-deployment-and-agent-runtime-design.md). Its
[seven closeout deliverables](docs/plan/29-managed-deployment-and-agent-runtime-design.md#6-order-measurements-and-completion)
define the remaining workflow and qualification.

- [x] Exercise the [M1 supplied-digest CPU pathway](docs/plan/29-deployment-operation-contract.md#local-supplied-digest-slice)
      through the local API, revision authority and WebSocket traffic.
- [x] Select M2 execution, source, publication and retirement contracts in
      [ADR-124](docs/adr/0124-remote-build-execution.md).
- [x] Implement bounded source snapshot capture, CLI preview/archive and verified extraction.
      [Source contract and local checks](docs/adr/0124-remote-build-execution.md#local-source-verification).
- [x] Add pre-revision source registration, target reservations and registry access accounting.
      [Local contract and PostgreSQL checks](docs/adr/0124-remote-build-execution.md#local-source-registration-and-access-accounting).
- [x] Add verified local source upload, expiring grant accounting and retention cleanup.
      [Upload contract and HTTP/PostgreSQL checks](docs/adr/0124-remote-build-execution.md#verified-local-source-upload).
- [x] Add executor jobs and leases, exact retained-source verification, and stop-confirmed
      capacity/source release. [Local lease authority](docs/adr/0124-remote-build-execution.md#local-executor-lease-authority).
- [x] Add durable launch intent and adapter inspection/stop reconciliation, verified with a
      trusted local process and interrupted launch-admission fixtures.
- [x] Verify, publish and read back local OCI exports under the leased source receipt, then
      hand off the digest-pinned image on the same parent.
      [Local publication evidence](docs/adr/0124-remote-build-execution.md#local-oci-publication-and-handoff).
- [x] Build the verified retained tree with the guest command and publish real BuildKit output
      through the same local operation. [Guest proof](docs/adr/0124-remote-build-execution.md#build-worker-command).
- [x] Bind one EC2 VM lifecycle to durable build dispatch and stop authority, covered with simulated
      EC2 responses. [EC2 proof](docs/adr/0124-remote-build-execution.md#ec2-build-vm-lifecycle).
- [x] Transfer verified source and one export through separate scoped guest grants, then publish
      through the trusted path. [Local BuildKit proof](docs/adr/0124-remote-build-execution.md#attempt-scoped-source-and-output-transfer).
- [x] Run the complete guest fetch, verify, build and upload workflow in the compiled worker with
      private stdin grants and scratch cleanup. [Guest command](docs/adr/0124-remote-build-execution.md#build-worker-command).
- [ ] Bind isolated BuildKit execution to the source and output contracts. Hosted storage,
      M3–M5 and qualification remain open.
      The [guest image recipe](infra/build-ami/README.md) is prepared and syntax-checked.
      AMI boot, private grant delivery and external network enforcement remain open.
- [x] Reuse the exact completed preparation receipt on unchanged deploy in the local operator path.
      [Implementation and boundary](docs/plan/29-deployment-operation-contract.md#exact-preparation-reuse).
- [~] Review the [D1–D5 Sema Agent Runtime and SDK draft](docs/plan/29-agent-runtime-contract.md).
      SDK implementation stays deferred pending a separate implementation decision.

Rule: single-writer per package; cross-package needs get filed here, never edited directly.
Statuses: [ ] todo · [~] in progress · [x] done (with evidence link)

2026-11-06 latest evidence: [final paired resident comparison](docs/verification/final-resident-comparison-20261106.md)
passes actual-image CPU preflight and H100 unpaused/control versus keep-pause/resume with completed
new audio, confirmed simulated playback and advancing native counters. All owned containers
terminated; 147 harness tests pass. This is narrow resident continuation, not Wave-2 closeout.
Next selected-path provider: deferred host-sample settlement with uncertainty/resume fencing.

---

## Black-box base tier — ADR-056 (2026-11-07)

- [x] **OPS-02 local load generation, 2026-11-15.** Seeded profiles, latency and capacity
  reporting, scoped usage reconciliation and real WebSocket/WebRTC fixture runs passed.
  Hosted capacity and provider costs remain open. [Verification](docs/verification/local-profiled-load.md)

- [x] **CLI-08 local session lifecycle, 2026-11-15.** Scoped session end, settlement receipts,
  WebSocket reference client and browser WebRTC video passed locally. The independent hosted
  journey remains in the master blueprint. [Verification](docs/verification/local-cli-session-lifecycle.md)

- [ ] **Backlog (2026-11-13): CORE-02 hosted CPU run.** Moved to the backlog at the user's
  request while they set up a Route 53 domain and an OIDC client that advertises PKCE S256.
  Infrastructure (P1), instance-role credentials (P4) and the orchestrator (P5) are built and
  verified offline. On resume, collect the inputs, pin the image digests, base AMI and release
  commands, freeze, dry-run, and request explicit approval.
  [Draft](docs/verification/ec2-cpu-worker-run-draft-20261113.md)
- [x] **CORE-02b worker AMI recipe and SSM relay channel, 2026-11-13.** The SSM relay, a FIFO
  deadlock fix and a pinned, credential-free AMI recipe passed simulated and local tests. Not built or launched.
  [Verification](docs/verification/local-worker-enrollment.md#worker-ami-recipe-and-hosted-relay-channel-2026-11-13)
- [x] **CORE-02 scaler-driven prepared allocation and EC2 controller, 2026-11-13.** The scaler
  allocates active prepared revisions for open organization apps, and `controller --provider ec2`
  is wired. Simulated EC2 only.
  [Verification](docs/verification/local-worker-enrollment.md#scaler-driven-prepared-allocation-and-ec2-controller-2026-11-13)
- [x] **CORE-02b EC2 prepared-worker launcher (simulated), 2026-11-13.** Pinned RunInstances with
  credential-free user data, outcome classes, tag-scoped listing and idempotent termination, with
  an allocator test on PostgreSQL. No AWS call was made.
  [Verification](docs/verification/local-worker-enrollment.md#ec2-prepared-worker-launcher-simulated-2026-11-13)
- [x] **CORE-02d local worker network profile and default-deny egress, 2026-11-13.** Pinned EC2
  security group and IMDSv2 hop limit, and internal-network app confinement with denied-path tests on Docker.
  [Verification](docs/verification/local-worker-enrollment.md#worker-network-profile-and-default-deny-egress-2026-11-13-core-02d-local)
- [x] **CORE-02 operator tooling, 2026-11-13.** `ingress-ca init`, `ingress-ca gateway-cert` and
  `worker-relay` passed unit tests and the Docker enrollment chain.
  [Verification](docs/verification/local-worker-enrollment.md#operator-tooling-2026-11-13)
- [x] **CORE-02f local workload-native probe, 2026-11-13.** An optional opaque spec exchange must pass
  through the mutual TLS route per generation before admission, recorded separately.
  [Verification](docs/verification/local-worker-enrollment.md#workload-native-probe-2026-11-13-core-02f-local)
- [x] **CORE-02f local gateway-path health before admission, 2026-11-13.** Gateways probe the
  declared health path through the mutual TLS route per generation, and admission requires it.
  [Verification](docs/verification/local-worker-enrollment.md#gateway-path-health-before-admission-2026-11-13-core-02f-local)
- [x] **CORE-02f local prepared-worker lifecycle checks, 2026-11-13.** Startup reports, confirmed-stop
  retirement and an operator lifecycle status passed PostgreSQL and Docker tests. The tests covered
  corrupt-bundle refusal, suspension with confirmed stop and wiped-scratch redownload.
  [Verification](docs/verification/local-worker-enrollment.md#prepared-worker-lifecycle-and-adversarial-checks-2026-11-13-core-02f-local)
- [x] **CORE-02e local hosted secret delivery, 2026-11-13.** Epoch-bound delivery of pinned
  versions to a prepared worker's starting or recycling replica passed PostgreSQL and Docker tests,
  including the disabled-version block. KMS custody remains open.
  [Verification](docs/verification/local-worker-enrollment.md#hosted-runtime-secret-delivery-2026-11-13-core-02e-local)
- [x] **CORE-02d local gateway-to-worker mutual TLS, 2026-11-13.** Epoch-bound worker certificates,
  a gateway-only worker ingress with generation checks, and gateway dials that refuse plaintext
  passed unit, PostgreSQL and Docker tests. Private subnets and egress policy remain open.
  [Verification](docs/verification/local-worker-enrollment.md#gateway-to-worker-mutual-tls-2026-11-13-core-02d-local)
- [x] **CORE-02b local worker-side challenge relay, 2026-11-13.** The bootstrap enrolls itself over
  a stdio operator relay with an in-memory key and an EC2 IMDSv2 or loopback-only test proof.
  [Verification](docs/verification/local-worker-enrollment.md#worker-side-challenge-relay-2026-11-13)
- [x] **CORE-02f local prepared-worker gateway path, 2026-11-13.** A granted WebSocket session
  through a durable gateway reached the prepared Docker replica and recycled it back through the
  readiness gate. [Verification](docs/verification/local-worker-enrollment.md#gateway-path-2026-11-13)
- [x] **CORE-02b local prepared-worker bootstrap, 2026-11-13.** `sema-app prepared-worker`
  verifies each epoch's bundle before claiming and ran one exact CPU replica on real Docker,
  including fenced rejoin and clean stop.
  [Verification](docs/verification/local-worker-enrollment.md#trusted-guest-bootstrap-2026-11-13)
- [x] **CORE-02b/02f local epoch-bound readiness, 2026-11-13.** The worker join rotates an
  epoch credential, verification is recorded for that epoch, and a PostgreSQL trigger requires
  the current epoch and exact prepared revision for `ready`. Guest bootstrap remains open.
  [Verification](docs/verification/local-worker-enrollment.md#epoch-bound-readiness-2026-11-13)
- [x] **CORE-02b local enrollment broker and artifact delivery, 2026-11-12.** One-use enrollment
  and allocation-bound delivery passed locally. EC2 identity and launch-profile checks used
  simulated provider responses. [Verification](docs/verification/local-worker-enrollment.md)
- [x] **CLI-06 CPU artifact preparation gate, 2026-11-12.** Scoped job grants, the CPU command,
  and exact revision allocation checks passed locally with MinIO, PostgreSQL, and a fake provider.
  [Verification](docs/verification/local-artifact-preparation-gate.md)
- [x] **CLI-06 hosted upload API rehearsal, 2026-11-12.** The hosted handler used MinIO for
  tenant-authorized direct upload, resume, verification, and deployment reuse.
  [Verification](docs/verification/local-hosted-artifact-upload.md)
- [x] **CLI-06 local MinIO preparation, 2026-11-12.** Version-pinned download grants and CPU
  materialization passed against a real MinIO server.
  [Verification](docs/verification/local-minio-artifact-preparation.md)
- [x] **CLI-06 local artifact upload, status, and reuse, 2026-11-12.** The CLI resumed after a lost
  chunk reply, verified the bytes, and staged the exact artifact manifest in PostgreSQL.
  [Verification](docs/verification/local-artifact-upload.md)
- [x] **CLI-05 local image build and publication, 2026-11-12.** BuildKit, authenticated TLS
  registry push and digest import, and exact PostgreSQL staging passed.
  [Verification](docs/verification/local-image-publication.md)
- [x] **CLI-04 local WebSocket starter, 2026-11-12.** `init`, offline validation, `app run`, and
  `app test` passed with real Docker, an exact image, a read-only artifact, and fresh processes.
  [Verification](docs/verification/local-websocket-starter.md)
- [x] **CLI-03 local packaging and diagnostics, 2026-11-12.** Version, help, completions and
  `doctor` are implemented. The four versioned executables and checksums passed reproducibility
  and install and upgrade checks on macOS and in offline Linux containers.
  [Verification](docs/verification/local-cli-release.md)
- [x] **CLI-03 local authentication, 2026-11-12.** Browser login with PKCE, `whoami`, organization
  requests, and logout passed local TLS and PostgreSQL checks. macOS Keychain was verified live.
  [Verification](docs/verification/local-hosted-identity.md#cli-browser-sign-in-2026-11-12)
- [x] **CORE-01e local settlement, 2026-11-12.** PostgreSQL and CPU WebSockets verified grant
  settlement after lost replies, abandoned holds, and failed handshakes. The running agent
  replaced a potentially touched process before readmission under `reuse`.
  [Verification](docs/verification/local-session-grants.md#cleanup-after-possible-upstream-contact-2026-11-12)
- [x] **CORE-02 local exact-worker gate, 2026-11-12.** Real PostgreSQL and Docker verified the
  pinned image, prepared artifact, runtime dummy secret, fresh process generations, startup failure
  evidence, and container and volume cleanup. [Verification](docs/verification/local-runtime-secrets.md)
- [ ] **Remaining CORE-02 release work.** Workload-specific preparation, hosted worker enrollment,
  restrictions and private routes, KMS-backed delivery, and hosted readiness and adversarial checks.
  [Blueprint](docs/plan/18-platform-blueprint.md#core-02--exact-releases-worker-isolation-and-readiness)

- [x] B1 app spec: validator, CPU echo, pinned Qwen and build-context-pinned Moshi examples implemented. [Local evidence](docs/verification/black-box-app-spec.md), [Moshi result](docs/verification/s3-moshi-result-20261108b.md).
- [x] B2 agent replica execution: CPU command and actual Docker echo run, serve, recycle and reap. [Local evidence](docs/verification/black-box-app-replica.md).
- [x] B3 local admitted WebSocket gateway, pinned sessions, lifecycle and metering. [CPU command + Docker evidence](docs/verification/black-box-app-gateway.md). Distributed authority and other transports remain outside this local proof.
- [x] B4 local CPU warm pools, queued scale-up, safe idle removal and full cleanup. [Two-container Docker evidence](docs/verification/black-box-app-pool.md). GPU scaling and distributed ownership remain unproved.
- [x] B5 Qwen3-Omni black-box proof PASSED on 2×H100 (2026-11-08): two native voice sessions, restart to idle baseline, two usage records, cleanup confirmed. [Result](docs/verification/app-launcher-preflight.md). Second-stack duplex proof also PASSED on one H100 with [Moshi attempt 2](docs/verification/s3-moshi-result-20261108b.md).
- **Scoped next tasks: [plan 12](docs/plan/12-scoped-roadmap.md).** One ACTIVE task at a time: S2 durable control plane → S3 customer surface (includes S1 second-stack duplex) → S4 GPU fleet → S5 pilot. Out-of-scope findings are logged here, not fixed.
  - [Detailed execution cards / Claude continuation](docs/plan/13-execution-handover-20261108.md): S3.1–3 independent proof/scope decision; conditional S4.1–5 allocator/shared authority/scaling/measurement/GPU proof; conditional S5.1–3 named pilot/required controls/week of evidence. No new GPU approval.
- [x] S4.4 load, reliability and cost harness (ADR-062): `sema-app load` with a data-driven probe, outcome attribution, exactly-once usage reconciliation, and cost per successful session-minute. The real-fleet proof passes twice. [Evidence](docs/verification/s4-4-load-harness.md).
- [~] S5.1 pilot readiness, 2026-11-11: selected an internal Moshi duplex-voice rehearsal with 60-second sessions and a one-slot capacity check. Local PostgreSQL and CPU echo verified tenant boundaries, capacity refusal and usage. External team acceptance, S3 and the S4.5 scope decision remain open. [Pilot brief and evidence](docs/plan/14-s5-pilot-readiness.md).
  - [ ] **Backlog: run the internal Moshi H100 rehearsal.** Local preflight passed with real Opus and a shortened process test. [Frozen plan](docs/verification/s5-moshi-plan-20261111.json): 20 one-minute attempts and one saturation check, one H100 for up to two hours, proposed $20 compute reservation. Reopen when the user is ready to approve the plan and supply fresh process-only Modal test credentials.
- [~] **Production backend foundation.** Gate A started locally with organization authorization, invitations, scoped service keys, secret references and a tenant-isolated echo deployment. The API, directory and CLI share the [Gate A contract](docs/adr/0063-organization-credentials-and-secret-references.md). [Backend plan](docs/plan/16-production-backend.md).
  - [x] Gate A local slice: organization and invite flow, scoped service keys, app-bound encrypted secret references, audit, and CPU echo registry deployment. [CLI walkthrough and PostgreSQL evidence](docs/verification/local-organization-onboarding.md).
  - [x] Gate B local slice: staging, promotion, rollback, pause, suspend and resume passed with real CPU sessions. Queued admission was fenced and suspension waited for worker stop confirmation. [Local evidence](docs/verification/local-deployment-staging.md) and [admission contract](docs/adr/0064-revision-promotion-and-admission.md).
  - [~] Gate C: organization-scoped app status, log snapshots, usage totals and UTC-window JSON/CSV passed local isolation and ledger reconciliation. Next backend work is live log capture and replay. [Local evidence](docs/verification/local-organization-operations.md).
- [x] **Local web console (CONSOLE-01, 2026-11-15).** Verified in the browser against the live organization API, PostgreSQL, and a Docker echo worker. A second organization could not access the first organization's app, logs, or usage. Hosted console access remains in CONSOLE-02. [Plan 19](docs/plan/19-web-console.md) · [Verification](docs/verification/local-web-console.md)
- [ ] S4.5 STOPPED for user scope review. Modal CPU rehearsal PASSED. GPU attempt 1 failed (image downloads at start-up; 30 min, not ready). Attempt 2 failed in the CPU prewarm with no GPU used (cause uncaptured, a launcher defect). Both attempts consumed; reservations total $254.31. [Attempt 1](docs/verification/s45-fleet-result-20261108.md), [attempt 2](docs/verification/s45-fleet-result-20261108b.md). Earlier proposal: [frozen proposal](docs/verification/s4-5-campaign-proposal.md), about $18.50, NOT approved. CPU blockers first: Modal provider adapter, advertised URL behind a tunnel, Opus input fixture, CPU rehearsal.
  - 2026-11-11: launcher step-output capture and JSON failure reporting implemented and verified with local CPU fakes. The original prewarm cause is unknown. Scope review and any future run authorization remain pending.
- [x] S4.3 demand scaling (ADR-061): waiters, a scaler under the controller lease, Docker provider, `sema-app controller`. The real-container proof shows a queued session admitted in 0.8 s, max_replicas held with refusal at the 20 s queue timeout, safe idle scale-down, controller kill and restart, and delete. Full race regression passes. [Evidence](docs/verification/s4-3-demand-scaling.md).
- [x] S4.2 shared control plane (ADR-060): token-scoped agent API, so agents hold no database credential. The six-container topology test passes twice: cross-agent pinning, agent and gateway kills, database pause, API outage fencing and recovery, delete. [Evidence](docs/verification/s4-2-shared-control-plane.md).
- [x] S4.1 replica allocator and ownership ledger (ADR-059): intent-first create, ambiguous results never retried, orphan adoption, fenced controller. 7 contract tests on real Postgres with a fake provider. S4 was started by user decision; S3 stays open. [Evidence](docs/verification/s4-1-allocator-reconciliation.md).
- [x] S2 durable, crash-safe control plane (ADR-057): Postgres directory, epoch-fenced agents and gateways, orphan reaping, exactly-once usage. All 8 process-level crash scenarios pass. [Evidence](docs/verification/s2-durable-control-plane.md). Next: S3.
- [~] S3 customer surface (ADR-058): registry, tenant keys, deploy API and CLI, private pulls, log tails, quickstart. Built; local process tests pass. Second-stack GPU/duplex proof PASSED; pending independent outsider onboarding. [Evidence](docs/verification/s3-customer-surface.md).
  - 2026-11-08: S3.1 attempt 1 recorded as INCOMPLETE (one session and usage row, no delete, assisted exit) — [result](docs/verification/s3-outsider-result-20261108-attempt1.md). S3.2 fix: the onboarding shell prompt is now marked `[sema-onboarding]`. Awaiting attempt 2.
  - Handover checkpoint: [partial user test observations](docs/verification/s3-outsider-observations-20261108.json) retain one echo session/usage row; full independent proof pending. Reported exit left owned shell alive; owner-assisted hangup triggered normal cleanup and all resources independently verified gone. Claude should collect actual user steps before rerun.
  - 2026-11-08: user volunteered for independent onboarding; [CPU environment and tester pack](docs/verification/s3-outsider-onboarding.md) ready and operator-checked. Human result NOT RUN. Literal S3 proof still needs echo + GPU unaided; both GPU attempts consumed, so a further independent GPU test requires an explicit scope decision.
  - 2026-11-08 GPU attempt 2: **PASS**, two duplex Moshi sessions, fresh generations, restart/baseline guards, two usage rows, retirement and cleanup. [Result](docs/verification/s3-moshi-result-20261108b.md). No further GPU run authorized. Older preparation and attempt-1 entries below are historical.
  - 2026-11-08 GPU attempt 1: FAIL at first probe (`AttributeError`) after app readiness; no completed sessions. Cleanup confirmed. Real sphn API bug fixed on CPU; 11 focused checks pass. [Result](docs/verification/s3-moshi-result-20261108.md). Attempt 2 needs fresh approval; stop/review if it fails.
  - 2026-11-08: Moshi Modal launcher built; shared stack CPU rehearsal passes (two sessions/restarts/usage/cleanup). [Evidence](docs/verification/s3-modal-launcher.md). Remote image build and GPU duplex proof require fresh approval and process-only credentials.
- **Found during S2 (out of scope, not fixed):** golangci-lint reports about 24 older findings in B2–B4 files.
  - errcheck on `CloseNow` and server `Close` in `pkg/gateway/app_proxy.go`, `pkg/appcontrol/*_test.go` and others;
  - gci import order in `main_test.go`, `app_replica_test.go` and `app_proxy.go`;
  - an unused field in `engine_restart_test.go`.
  - The S2 files themselves are clean.

## Wave 0 — Scaffold (concurrency 1)
- [x] Repo tree + git init + plan docs imported into docs/plan/
- [x] CI workflow stub (go build/test, buf lint, ruff)
- [x] Lint/format configs: .golangci.yml, ruff.toml, .editorconfig
- [x] protocol/ buf skeleton + session + metering protos (contract wall v0)
- [x] cmd/ stubs (sema-cp, sema-gateway, sema-agent) + pkg/ doc-only stubs
- [x] runner/ + adapters/ + bench/ python package skeletons (ruff-managed)
- [x] infra/ providers.yaml + dev compose + terraform placeholder
- [x] docs/adr/0001..0012 from plan 03
- [x] Install buf on dev machine (`make buf-install`) and run first `make generate` — DONE: buf 1.75.0 + protoc-gen-go v1.36.12 via go install; `make green` verified `CODEGEN_BUILD_GREEN`

## Wave 1 — Core (concurrency 2)  [blocked by: buf generate green in CI]
- [x] **Core agent:** directory pkg — epoch ledger (CAS insert on (session_id, lease_epoch)),
      lease heartbeats, expiry sweeper, invariants I1–I6 unit tests
      → DONE in 2 commits: MemLedger + CAS + sweeper detection-only (I1/I2/I4/F9 under `-race`),
        then PgLedger+ADR-005 integration: one shared invariant exerciser passes BOTH
        implementations (32-way CAS race through the Postgres PK guard included).
        `make test-pg` runs it; CI runs it against a postgres:16 service (ADR-005).
        NOTE: pgx v5.12 requires go ≥1.25 → module bumped go 1.25.0 (CI updated to match).
- [x] **Core agent:** protocol v0 finalization — typed event vocabulary (OpenAI-Realtime-aligned
      + platform events), envelope rules (02 §5)
      → DONE: `events.proto` — StateLossReason/RejectionReason enums + ResumeRequest/
        ResumeAccepted/StateLost/PlaybackAck/SessionTakenOver; Envelope grew a typed
        `oneof platform_event` (additive, FILE-breaking safe). OpenAI-aligned media/text
        stays JSON-over-payload_json per decision in events.proto header comment.
        buf lint STANDARD green (PACKAGE_VERSION_SUFFIX off, documented: v0 is pre-1.0 by design).
        PlaybackAck wired now = the playback-ledger contract Wave 2 builds against (ADR-011).
- [x] **Sim agent:** bench deterministic fleet simulator skeleton + scenario format harness
      → DONE (merge gate passed: 12 pytest + ruff green, verified independently by coordinator).
        FleetSnapshot/SimClock/5 fault injectors/CH-01..30 declarative catalog (CH→I1–I6+B1–B4
        mapping auditable per plan 05). Scaffold stub `bench/scenarios/` removed at merge.
        Seams (`apply_fault`, `script_for`, `catalog.run`) raise NotImplementedError → Wave 4.

## Wave 2 — Transport (local integration complete; GPU qualification pending)
- [x] Implement the bounded private Stage0 deferred host-settlement operation and retained uncertainty
      across frontend/core/worker, with read-only capture afterward and no unsafe resume/reuse.
      28 focused CPU tests pass; see ADR-054 and docs/verification/deferred-host-sample-settlement.md.
      Full engine CPU suite: 1,105 passes; 164 validation-harness tests pass separately.
      v0.27 H100 attempt refused before capture/resume; v0.28 fixes the reproduced native binding
      locally. Raw failure preserved, all owned containers terminated, no GPU retry.
      A separately user-authorized v0.28 H100 retest subsequently refused its initial worker-ready
      check before binding/mutation/capture/resume; exact pending predicate remains unisolated.
      See docs/verification/settlement-binding-retest-20261106.md; no workaround or automatic retry.
      Actual-device settlement and all-stage restore/activation remain unqualified.

Resumed and verified 2026-11-03. ADR-014 records integration/recovery boundaries.
Evidence and reproduction: [docs/verification/wave2.md](docs/verification/wave2.md).

Next bounded milestone: [scope control](docs/verification/wave2-scope-control.md). Freeze one supported
candidate deployment/state-provider map, then demonstrate the actual engine state round trip or report
the concrete missing provider. Additional component work must map to that path or an observed safety
failure. Full closeout criteria and paid-run blocks remain unchanged.

- [x] Freeze the explicit one-session V1 development profile and resolved inheritance configuration,
      including graph/codec/processor policy; [map actual state providers](docs/verification/wave2-state-provider-map.md).
      Five focused CPU checks pass; native typed config, runtime propagation and image attestation remain open.
- [x] First feasibility review: complete coordinated export/import/activation is absent. Existing mel
      snapshot, inspection and cleanup helpers cannot provide an all-stage state round trip.
- [x] Implement the first actual Thinker/streaming frontend CPU component export and detached import,
      including pinned processor snapshot/configuration and explicit audio-encoder KV. Sixteen focused
      checks / 784 full CPU checks pass; [evidence](docs/verification/stage0-component-state-codec.md).
      CUDA/opaque caches, distinct storage views and unknown dynamic fields refuse; no serving activation.
- [ ] Establish actual selected-runtime state survivors at the idle boundary and implement their
      providers: AR KV/input/generators, Talker/Code2Wav and device transfer/fences. Bind the Stage0 codec
      to native settled capture/apply; attest real processor/model/config dependencies.
- [x] Add private keep-paused native → local UniProc → worker → Stage0 component capture, preserving
      resident requests/slots/KV. [Evidence](docs/verification/stage0-worker-capture.md): 31 focused CPU
      checks. This is a private CPU entry; frontend authority/frontiers/publication, GPU copies and
      worker restore/activation remain open. No new full checkpoint or GPU capability is enabled.
- [x] Add scheduler-planned committed full-attention KV capture and detached logical-page restore,
      verifying native layouts and the authoritative frontier. Explicit Stage0 host copies are authored.
      [CPU evidence](docs/verification/ar-kv-component.md): 893 full checks pass; no CUDA execution or
      native target activation is qualified. Component byte limits remain engineering guards.
- [x] Add isolated native full-attention target reservation, fresh page mapping, verified copy/readback
      and zero/free discard. [Evidence](docs/verification/native-kv-target.md): 32 focused / 925 full
      CPU checks. Caller-supplied native Request and exclusive target barrier required; metadata/RNG,
      worker registration, native restore control and all-stage activation remain missing. CUDA unqualified.
- [x] Add private paused native/worker request metadata capture, detached native Request/CachedRequestState
      and advanced private RNG restoration, with process RNG staged but not installed. Cross-check KV
      frontiers before native reservation and bind the actual native worker wrapper. [Evidence](docs/verification/native-ar-request-state.md):
      88 focused request / 36 updated KV target cases; 1,017 full CPU checks. No worker registration,
      global RNG application, all-stage activation or GPU qualification is claimed.
- [x] Add quarantined parked AR registration and verified detach: native queues/wait count/cache owners,
      staged-component commitment revalidation and explicit KV handoff. Native next-input batch/page-table/
      sampling preparation retains the advanced private generator. [Evidence](docs/verification/quarantined-ar-installation.md):
      40 new / 164 affected / 1,057 full CPU checks. No native/public restore endpoint, model/audio-stage
      activation or GPU qualification is enabled; mixed-prompt-mask installation explicitly refuses.
- [ ] Complete the selected native target path: native/runner all-stage restore wiring, process RNG application,
      remaining position/device restore and coordinated activation, Talker/Code2Wav state (or verified drained-state
      reconstruction), all-component validation and atomic activation. Bound large-state transport/
      host/device workspaces against the actual measured qualification profile.
- [ ] Demonstrate one actual all-stage state round trip and continuation with coherent input/output/
      heard frontiers. Establish surviving KV/codec/RNG state at the selected boundary; no FakeEngine/
      transcript substitute or assumed empty components.

- [x] Coordinator local merge gate: Go race tests + isolated Postgres, Python tests,
      executable G1-G7 local suite, protocol generation/lint, format/lint and depguard walls.
- [x] Gateway local WS: directory-authorized epochs, bounded ordered buffers, playback receipts/acks,
      authorized resume/takeover, session + tenant reconnect caps, fenced metering sink, replay limits.
- [x] Agent+Runner local slice: Go process supervision/runtime, TTL-aware emission gates,
      refresh-or-fence/park, Python generated envelopes + ticks, manifest-last NVMe snapshots,
      verified restore + old-owner rejection. Go gateway → Python runner integration passes.
- [x] Adapter local slice: strict profiles, fake-engine semantics, executable G1-G7 local suite,
      documented vLLM-Omni WS binding + real-engine runner mapping (tested against a local WS server).
- [x] Real-engine smoke on one H100: audio generation, engine-resident reconnect and explicit
      truncating playback acknowledgment passed. See docs/verification/gpu-validation-status.md.
      Cold startup 391.471s; first audio 4.509s; resume 19.834ms (loopback only). GPU stopped.
- [x] Prepare bounded history inspection, continuous single-session soak and lifecycle probes;
      36 local validation checks pass, including cumulative-duration mapping and late-ACK history.
      GPU attempt 4 timed out on history acceptance; cancelled-item filter fixed locally, not GPU-retested.
      Attempt 5: public stored-item prefix and late-ACK proof passed on H100. Soak aborted at
      91.467s on missing recurring output. All containers stopped; no retry authorized.
      Corrected question fixture/turn protocol verified locally, not GPU-retested.
      $18.83 reserved of $19.20 approved; full state/pause/allocator hooks required (ADR-016).
- [ ] GPU qualification: measured profiles, 60-minute soak, final heard-history reconstruction,
      actual export/restore/pause hooks and real G1-G7 evidence. See adapters/GPU.md.
- [x] Encrypted shared checkpoint foundation: immutable S3 state/manifest, per-checkpoint AES-GCM
      with KMS wrapping, Postgres-fenced final publication and verified previous-checkpoint fallback.
      Real Postgres + local S3/KMS emulator + two Python FakeEngine processes pass; see ADR-023 and
      docs/verification/encrypted-checkpoints.md. Library/test integration only.
- [ ] Managed checkpoint capture/apply/recovery integration, host I/O/concurrency/retention budgets,
      tenant-scoped cloud KMS/bucket policy, key operations and real provider qualification.
- [x] Real-engine default runner entry and configured real-agent execution mode: immutable pin/binding
      readiness, asynchronous output, idle lease watchdog, native receipt verification and bounded
      playback retention. FakeEngine remains explicit test/dev execution only. Local native WebSocket
      protocol fixture tests pass; see ADR-024 and docs/verification/real-runner-readiness.md.
- [x] Offline GPU seal preflight and launcher refusal before reservation/auth/upload; baseline hour
      clearly separated from full Wave-2 qualification. Current result is blocked, not sealed.
- [ ] Real all-stage engine state/quiesce/pause/export/import, unknown-worker native-removal verifier
      and GPU release qualification; required before full managed recovery qualification.
      Successful cleanup requires the experimental contract below; no fake state substitute is allowed.
- [x] Correct native-release safety: matching session.closed alone cannot free capacity. Require literal
      resources_released=true for the exact native session plus runner reap; legacy/failed cleanup
      retains reservations. Local source-method, real runner and Postgres checks pass; see ADR-027.
- [ ] Build/qualify the experimental engine cleanup image, verify actual native reuse and implement
      unknown-worker/removal reconciliation. Current pinned image lacks the stronger release proof.
- [x] Written Wave-2 full-run vs baseline acceptance and Gate-B thesis comparison, with a bounded
      offline cost preview. No new budget approved/reserved and no GPU run launched by preparation.
- [x] Native journal consumption receipts through gateway -> authenticated dedicated RPC -> supervised
      real process -> native session.event_ack. All output types, ordered digest checks, client-control
      rejection, old-agent fail-closed behavior and bounded pending events pass locally; see ADR-026.
- [ ] Complete real engine state extension described in docs/verification/engine-state-extension-workplan.md;
      public plugin bookkeeping is not a complete KV/codec/RNG snapshot. No full state capability exists.
- [x] User-authorized experimental engine path and detailed staged scale/build plan:
      docs/plan/09-engine-and-platform-scale.md; reproducible cleanup patch in engine/.
- [ ] Execute E1-E5: complete owner inventory, safe barrier/resume, state codecs/staged import,
      private heard-context + allocation instrumentation and configured integrated qualification harness.
- [x] First source state foundation: 42-owner / 408-field drift ledger, bounded model/selected-worker
      metadata, private native inspect/query and exclusive idle-turn barrier/resume. 104 CPU checks;
      exact patch replay verified. E1/E2 remain partial. See ADR-028 and engine-state-foundation.md.
- [x] Preserve uncertain native capacity across explicit close, started-open rollback, request cleanup
      and failed stage reopen; require independent worker/transfer absence before release.
- [x] Implement the scoped resident native worker/transfer absence verifier (patch 0050 / v0.49),
      with separate finished-owner retirement, all-stage census and frontend frame/queue checks.
      1,517 engine CPU checks pass; see docs/verification/resident-session-release.md.
- [ ] Confirm that verifier on exact H100, then pass one continuous 3,600 s resident session.
      Private heard-context, memory, faults and integrated serving/image proofs remain open.
      Exact export/import and its wire/heard restore frontiers are parked under the 2026-11-07 scope decision.
- [x] Paused scheduler/KV ownership census through every exclusive native stage, deferred-free detection,
      exact-stage report validation and native lease recheck. Guarded core/worker/Talker finished-state
      settlement requires existing finish notifications and pre/post device/ownership fences. Four-patch
      source candidate passes 185 CPU checks. Separate vLLM owner ledger: 12 owners / 238 fields.
      E1 remains partial; no checkpoint, full absence or GPU readiness claim. See ADR-030.
- [x] Receiver-thread drain acknowledgement after in-flight polls, fenced re-registration, stale queue
      purge, remaining-owner refusal and bounded cancellation. Five patches pass 203 CPU checks; Omni
      ledger 49 owners / 491 fields. Chunk-adapter scope only; full worker absence remains false. ADR-031.
- [x] Reproduce and fence late worker connector payload publication after cancellation/replacement,
      including same-object reuse and binding changes. Six patches reconstruct; 227 CPU checks pass.
      Omni ledger 52 owners / 563 fields. Worker drain, full absence and restore remain open. ADR-032.
- [x] Observe worker payload receive/send iteration frames and declared maps from a paused local stage;
      refuse active I/O/callbacks, remaining evidence, unknown layouts and changed ownership. Seven
      patches reconstruct; 261 CPU checks pass. Omni ledger 53 owners / 569 fields. Async model outputs,
      transfer internals, complete absence and restore remain open. See ADR-033.
- [x] Track V1 worker output work before execute/sample through successful async get_output, covering
      detached AR builders, generation wrappers and D2H snapshot waits. Pending, abandoned and failed
      outputs block idle observation. Eight patches pass 285 CPU checks; Omni ledger 59 owners / 606
      fields, dependency 15 / 264. No complete output/device absence claim. See ADR-034.
- [ ] Complete output/batch/device and payload-connector ownership; attest the disabled native-KV
      mode in the actual candidate. Enabled KV-transfer drain needs implementation if configured.
      Implement verified uncertain-worker reconciliation; abandoned/error outputs have no reset/reap path.
- [x] Retire six selected last-step feedback references behind output/payload, batch-update, device
      and native scheduler fences. Recognize constructor-disabled payload runtimes; refuse required
      missing/partial runtimes. Nine patches pass 331 CPU checks; Omni ledger 60 / 623, vLLM 17 / 288.
      Fixed buffers, processor-private state and whole-session absence remain open. See ADR-035.
- [x] Observe the disabled native-KV component, including startup routing metadata, typed manager and
      alias/callback/resource checks, with paused worker/native fences. Ten patches pass 396 CPU checks;
      Omni ledger 63 / 655, vLLM 17 / 288. Enabled transfer modes, payload connector internals and whole
      session absence remain open. See ADR-036.
- [x] Track connector-local SHM mappings before construction through confirmed close, retaining partial
      and uncertain outcomes; expose retirement through paused native/worker/payload fences. Eleven
      patches pass 442 CPU checks; Omni ledger 64 / 663, vLLM 17 / 288. Peer/other connector and decoded
      payload ownership, complete absence and restore remain open. See ADR-037.
- [x] Retire scheduler chunk-transport loop frames before idle waits and failed-request traceback
      references from log arguments. Observe declared adapter data, queues/failures/confirmations,
      tracked-name ledger and local mappings through paused native controls with loop/ownership
      fences. Twelve patches pass 493 CPU checks; Omni ledger 64 / 664, vLLM 17 / 288. Callback-private
      state, other processes, whole-session cleanup and checkpoint/restore remain open. See ADR-038.
- [x] Retire tracked idle vocoder runtime reference files and declared feature/setup cache entries
      behind worker/native output/payload/device/scheduler checks. Preserve normal warm caching and
      refuse uncertain/active/unknown owners. Thirteen patches pass 548 CPU checks; Omni ledger
      65 / 698, vLLM 17 / 288. Shared codec/graph aliases, complete cleanup and restore remain open.
      See ADR-039.
- [x] Add opt-in separate private Whole-Euler arena/slot graph lifetimes and guarded idle graph/
      arena/unowned-slot retirement. Poison uncertain capture/sync/reset state and block reuse.
      Fourteen patches pass 590 CPU checks; Omni ledger 69 / 762, vLLM 17 / 288. CUDA capture/reset,
      HiFT/encoder/other codec owners, complete release and restore remain open. The flag defaults
      off and is not in the platform image. See ADR-040.
- [x] Add opt-in private HiFT/CFM-step graph generations and guarded pair retirement through the
      native/worker/model controls. Retain uncertain warmup/capture/reset ownership; refuse incomplete
      caches. Fifteen patches replay; 627 CPU checks pass. Omni ledger 72 / 811, vLLM 17 / 288.
      Defaults stay off and CUDA remains untested. Encoder shared/exact/sentinel graphs, global
      verification, complete release and restore remain open. See ADR-041.
- [x] Add opt-in terminal Flow encoder shared/exact/sentinel graph retirement, partial-capture ownership
      and concurrent/terminal execution guards. Deduplicate backend aliases through native/worker/model
      controls; refuse unknown/uncertain owners and require a rebuilt stage after close. Sixteen patches
      replay; 672 CPU checks pass. Omni ledger 75 / 854, vLLM 17 / 288. Defaults stay off and CUDA is
      untested. Other owners, global absence verification, complete release and restore remain open.
      See ADR-042.
- [x] Add idle built-in sampling processor request/cache-reference validation and explicit retirement
      behind worker/native scheduler/output/payload/device fences. Refuse unknown/custom/live owners
      and poison uncertainty; preserve fixed buffers and ordinary later updates. Seventeen patches
      replay; 712 CPU checks pass. Omni ledger 75 / 854, vLLM 21 / 305. Fixed buffers, executor/output
      and external aliases, whole-session absence and complete state recovery remain open. See ADR-043.
- [x] Add opt-in output-thread per-frame ownership and bounded Future-based local prefix drain.
      Return from payload frames before queue waits; wait for all earlier trackers and clear retained
      serialization buffers before confirmation. Unknown failure retains owners and signals core failure.
      Eighteen patches replay; 733 CPU checks pass, including real local ZeroMQ and pinned encoder code.
      Omni ledger 79 / 874, vLLM 21 / 305. Defaults stay off; queue tails, executor Future/callback/result
      owners, fixed buffers, complete cleanup and state recovery remain open. See ADR-044.
- [x] Add opt-in local execute/sample Future registration, normal-completion/object-retirement checks
      and native empty-batch-queue observation that fences new tracked launches. Preserve Future APIs
      and phase locks; reject unknown executors and retain uncertainty on cancellation/error/abandonment.
      Reentrant metadata locks handle GC callbacks during allocation. Nineteen patches replay; 763 CPU
      checks pass, including pinned core step/batch-queue methods. Omni 82 / 883, vLLM 21 / 305.
      Defaults stay off. External result/callback owners, fixed buffers, complete cleanup/state recovery
      and integrated GPU qualification remain open. See ADR-045.
- [x] First acknowledged transfer cleanup: preserve partial-write/cleanup evidence, await sender-thread
      marker through native Future utility, require explicit ID binding and bound cancelled markers.
      134 CPU checks pass, including 30 real POSIX/thread cleanup checks. Names-only scope; complete
      absence verifier remains false. See ADR-029 and docs/verification/confirmed-shm-cleanup.md.
- [ ] Production transport/storage qualification: lifecycle/media gRPC now passes locally with mTLS;
      production agent/directory identities, WebRTC media path, cloud storage and provider deployment
      remain. Local tests do not certify these production paths.

## Wave 3 — Intelligence (concurrency 3) [local/mock dependencies green; GPU qualification still pending]
- [x] Conservative admission + pure placement core: D7 α=0.80, measured-profile rejection,
      Shape-A container budgets/caps, isolated Shape-B costs, non-pausable dedicated GPUs,
      deterministic fleet properties and fault snapshots. Evidence: docs/verification/wave3-core.md.
- [x] Enforce per-package coverage floors in CI; directory loss/recovery-wire regressions pass.
- [x] Durable capacity + directory-epoch activation foundation: atomic RESERVED intent, identical retry,
      ready ACK, stop-confirmed release and shared-budget accounting. Real Postgres race/rollback tests.
      See docs/verification/durable-activation.md and ADR-017. Internal API only, not serving integration.
- [x] Authenticated local lifecycle HTTP service + agent start/adopt/stop reconciliation controller.
      Real Postgres integration and runnable --dev-fake service pass; execution is simulated.
      See docs/verification/session-lifecycle.md and ADR-018.
- [x] Local managed Python runner ready/lease handshake + authenticated gateway streaming.
      Actual FakeEngine child, Postgres and HTTP/WebSocket tests pass; renewed lease reaches child.
      See docs/verification/managed-python-streaming.md. No GPU or production RPC qualification.
- [x] Local capacity-preserving managed resident resume/epoch rebind and replay proof.
      CAS contention, rollback, failed-rebind retry, real Python/WebSocket handoff and stale-owner
      fencing pass. See docs/verification/managed-resume.md and ADR-020.
- [ ] Durable cross-gateway replay/recovery and production resume credentials/agent RPC qualification.
- [x] Generated CP-agent lifecycle gRPC + independent lease-confirmation RPC with mutual TLS.
      Separate Go binaries, Postgres and Python FakeEngine pass; disconnects retain capacity.
      See docs/verification/agent-lifecycle-rpc.md and ADR-021. Lifecycle-only local qualification.
- [x] Bounded authenticated Envelope media RPC: Relay consumption ACK + single-consumer Watch,
      epoch-aware fencing, explicit terminal gap/overflow handling and separate-binary Python streaming.
      See docs/verification/agent-media-rpc.md and ADR-022.
- [ ] Durable stream-gap/cross-gateway recovery and exactly-once input/replay qualification.
- [ ] Production agent registration/PKI/fleet ops + real-engine runner integration, recoverable execution registry,
      execution-failure/state-lost reporting, production tenant identity, multi-agent routing and managed takeover,
      measured-profile ingestion/freshness, tenant quotas and learned SLO frontier from real traces.
- [ ] Metering ingest + billing fold (idempotence property tests)
- [ ] SDK py/ts + CLI skeleton

## Wave 4 — Integration (concurrency 2)  [blocked by: Wave 3]
- [ ] Chaos CH-01..CH-30 wired in GPU CI; runbooks R1..R8 drafted
- [ ] OTel/Prom/ClickHouse dashboards (cardinality rule: no session labels in Prometheus)

## Wave 5 — Product (concurrency 2)  [blocked by: Wave 4]
- [ ] Console Session Economics v1
- [ ] World-model adapter (Track-A candidate from week-0) — moved to Wave 6 if Track-A pending

## Standing
- [ ] Decide provider quotes → sign Slot A/B (owner: founder; blocks GPU CI)
- [ ] Week-0 Track D: 10 interviews booked

Current GPU activity (2026-11-04): none. Corrected attempt 6 was interrupted after a
23-minute/439-audio-chunk checkpoint; Modal reported sandbox shutdown. Original cause unresolved.
All containers stopped. Reservations $28.67 of $29.20 approved; no retry authorized.
See docs/verification/gpu-attempt-06.md. Full-hour and engine-state qualification remain open.
