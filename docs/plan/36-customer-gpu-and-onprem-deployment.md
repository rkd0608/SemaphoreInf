# Plan 36: customer-owned GPU deployment and on-premises installation

December 15, 2026. Planning and documentation only. Accepted scope and priorities are distinguished from proposed technical designs and unverified capabilities.

Build Semafore readiness in two releases: hosted management of customer-owned GPUs first, then a complete customer-operated on-premises installation. Hosted management must support both hosted and customer-local inference routing, configurable per customer. This roadmap is proposed implementation work; no implementation or live execution is authorized by its creation.

## Scope, current evidence and reference

Accepted choices: both deployment models; hosted management first; both inference routes configurable per customer. The user left internet independence open and has no customer environment identified. Exact hardware, cluster integration, workload/SLOs, data policy, operators and recovery targets remain decision gates before customer qualification.

**Proposed reference only:** one organization, one pre-provisioned Linux NVIDIA server, Docker/systemd, exclusive whole GPUs and one pinned HTTP/WebSocket model. Select exact OS, GPU, driver/toolkit/CDI, image/model, resource budget and device ownership before running a hardware test. This reference neither promises arbitrary hardware support nor excludes later Kubernetes/Slurm integration.

Read alongside the [repository readiness audit](../verification/onprem-deployment-readiness-20261215.md), [shared planning brief](https://chatgpt.com/space/page_5613c1178cf48191a9f3a0b3f9521b5c) and [shared roadmap](https://chatgpt.com/space/page_43ff70df9d408191b7a2908077869702). Audit baseline is Git HEAD `d832bf16489f2f083ff7d3b8908884b8ef4241fc` plus inspected working-tree changes. This document records planning and documentation work only. It introduces no runtime implementation, release enablement or hardware evidence.

**Latest source update, December 15, 2026:** `Store.RegisterReviewedHost`, optional `retained_hosts` controller configuration and `retained-host-qualification` are now locally implemented. The registration wrapper still uses the Nebius-specific observer. The qualification packet records `prepared_not_executed`, all rows `pending`, and paid authorization `not_granted`. Reuse these foundations rather than rebuilding them. They do not establish generic bare-metal enrollment, installation, live registration, GPU safety or restart recovery. Source: `docs/verification/retained-host-registration-20261215.md`, `cmd/sema-app/host_registration.go`, `cmd/sema-app/host_qualification.go`, `pkg/directory/appdir/host_registration.go`.

## Milestone sequence

```mermaid
flowchart LR
  M0["M0 Contracts and reference"] --> M1["M1 Host onboarding"]
  M1 --> M2["M2 Real GPU lifecycle"]
  M0 --> M3["M3 Both inference routes"]
  M1 -. "Host integration" .-> M3
  M2 --> M4["M4 Hosted pilot readiness"]
  M3 --> M4
  M4 --> M5["M5 Full on-premises distribution"]
  M5 --> M6["M6 On-premises qualification"]
```

| Milestone | Deliverable | Depends on | Exit evidence | Proposed owner role |
|---|---|---|---|---|
| M0: contracts and reference freeze | Customer-host trust, ownership, routing and failure contracts; supported reference and finite qualification plan | Audit and accepted scope | Reviewed contracts and versioned input/evidence checklist; unresolved choices have explicit stop gates | Platform lead with security and operations |
| M1: customer-host onboarding | Repeatable install, scoped registration, inventory/preflight, revoke/drain/remove | M0 host contract | Fresh reference host enrolls through ordinary operations; wrong/stale/drifted identity refuses; customer assets preserved | Host/runtime engineering |
| M2: actual GPU lifecycle qualification | Useful model deployment, isolation, cleanup and failure evidence on exact hardware | M1; reviewed hardware packet and execution authorization | Required real GPU/isolation/restart rows pass within their stated scope; unknown cleanup holds capacity | Runtime engineering with qualification operator |
| M3: configurable inference routes | Hosted route plus scoped customer-local gateway, policy-bound endpoints/grants and lifecycle control | M0 route contract; M1 host integration | Local control/API/fault evidence plus functional tests of both configured paths; actual network/GPU acceptance joins M4 | Gateway/control-plane engineering |
| M4: hosted-management pilot readiness | Both routes qualified end to end, operational release and independent operator journey | M2 + M3 + applicable inherited hosted gates | Frozen report demonstrates useful output, security boundary, failures, usage and upgrade/operational behavior | Platform/operations with pilot operator |
| M5: on-premises distribution | Customer-local control/data services with secure installation, identity/storage/key integration and operations | M4 as product-priority gate; reuse M0–M3 contracts | Repeatable candidate install and local integration; complete dependency and upgrade/restore contract | Release/operations engineering |
| M6: full on-premises qualification | Real workload and lifecycle proof through the local installation | M5 + frozen customer/reference acceptance profile | Install, use, failures, upgrade and restore demonstrated by an independent operator; connectivity claim matches tests | Qualification/operations with customer operator |

Dependencies are readiness gates, not a demand to wait for GPU access before all local work. M3 contract/design and bounded local development can proceed while M2 hardware inputs are pending. They converge at M4. Full on-premises release work follows hosted-management priority; reusable contracts and dependency inventory begin in M0.

## M0 — settle the boundaries before implementation

**Outcome:** implementers can identify who may own a machine, authorize an allocation and receive inference bytes. Produce a small ADR/spec set and a reference acceptance sheet. Choose an enrollment proof suitable for customer-administered machines; distinguish customer-admin approved inventory from stronger hardware attestation instead of claiming cloud-level proof on bare metal.

Deliver a host/site/pool ownership model; host and gateway credential issuance/rotation/revocation; exact route policy and endpoints; resource ownership (whole server or exclusive GPU subset); supported install privileges; model/transport/profile pins; artifact/secret/log/metadata residency; and a finite safety/fault matrix. Record customer versus Semafore operator duties and the data allowed in support diagnostics.

**Proposed gateway contract:** keep authoritative admission, quotas and ownership in hosted management; customer gateways receive narrowly scoped API credentials, never shared hosted database credentials or fleet-wide gateway authority. Bind their identity to customer/site/routes/apps, scope worker destinations, bind grants to the approved route, publish authoritative client endpoints and make readiness valid for the selected route. This needs a reviewed design before M3 implementation.

**Proposed first failure policy:** customer-local traffic never silently falls back through hosted ingress. New sessions need hosted control availability; active sessions continue only within valid authority, then fail explicitly. Record exactly what happens during route-policy changes, certificate expiry and control partitions. This is still a proposal; autonomous local admission or extended disconnected operation changes the authority design and must be decided before that work.

**Exit gate:** the host and routing contracts state supported behavior, incompatible cases and evidence required for every claim. Exact test profile and execution authorization can remain pending; no hardware row is represented as runnable or passed until its inputs exist. Customer-specific choices stay explicit and block only the corresponding qualification or capability promise.

## M1 — install and enroll customer-owned hosts

**Outcome:** an operator installs Semafore on a pre-provisioned supported server and adds capacity to the correct customer pool without treating the machine as disposable cloud capacity.

Reuse durable host/assignment accounting, `RegisterReviewedHost`, challenge enrollment, host versus allocation identities, private state and the existing runtime supervisor. Add the customer-machine verifier/approval path, operator/API/CLI workflow and installer/preflight appropriate to the M0 trust model. The current retained-host configuration wrapper is Nebius-specific; generalize only the boundary required by the reference, preserving independent verification and ambiguous-state holds.

Preflight reads actual OS/kernel/cgroups/container runtime, driver/toolkit/CDI, GPU UUID/type/VRAM and health, permitted management socket, CPU/RAM/disk reserve, identity/certificates and allowed network endpoints. Enrollment must not mark a host ready until authenticated inventory and runtime gates pass. Explain unsupported profiles and actionable remediation.

Provide upgrade/repair, inventory drift/quarantine, revoke, graceful drain and removal. A workload release never destroys customer hardware; uninstall removes only explicitly owned platform state after workloads are reconciled. Unknown processes, mounts, devices or unresolved assignments are reported rather than force-cleared.

**Validation:** local real-database integration for identity/accounting/idempotency and stale epochs; clean install on the selected Linux reference; forbidden identity, wrong inventory, expired credential, duplicate host, partial install and interrupted enrollment cases. Check that private keys/credentials do not appear in logs, commands or generated public configuration. Actual GPU safety remains M2.

## M2 — prove the GPU execution lifecycle

**Outcome:** an exact customer-style server runs an ordinary pinned model through normal Semafore APIs and can safely release/reuse capacity. Reuse the existing retained-host qualification rows; adapt the identity observation to M1 rather than replacing GPU proof with fixtures.

| Row | Exercise and required observations |
|---|---|
| Identity | Actual host/profile/device readback; correct controller/host/agent epochs; registered booting state becomes ready only after authenticated enrollment. |
| Useful allocation and reuse | Two successive real GPU allocations on the same host; exact effective UUIDs, actual useful output and distinct process/allocation identities; confirmed process absence and baseline memory before reuse. |
| Payload and resource isolation | Synthetic artifact/secret/writable canaries; effective CPU/RAM/PID/disk/network/device limits; denied management socket/host/sibling/metadata paths; allowed inference remains useful. |
| Sibling behavior | CPU sibling cannot access GPUs or another allocation's secrets. If distinct-GPU sibling isolation is claimed, use at least two physical devices and two GPU allocations; the one-GPU packet cannot prove it. |
| Cleanup uncertainty | Inject test-owned residue/lost stop reply; retain assignment/GPU reservations and refuse reuse until independent cleanup readback. Do not reset or kill unrelated/sibling work. |
| Controller and agent restart | Stale epochs cannot dispatch; actual workload state reconciles; no duplicate assignment/accounting; record successful recovery separately from safe quarantine. |
| Host reboot and drift | Approved reboot or controlled inventory/profile drift; identity rechecked and capacity withheld until the actual runtime is known. Retain interruptions and session-loss outcomes. |

Use synthetic test data and exact test-owned resources. Freeze images/binaries/configs, input/output and source identities, actual effective runtime/device state, raw failures and cleanup/retention evidence. A safe quarantine may pass a safety assertion but does not pass a recovery or availability promise.

**Prerequisites and stop gates:** exact reviewed reference host and probe image, current source review, named operator and permitted fault actions, required resource registration, and fresh concrete approval for paid/cloud execution. This roadmap does not authorize procurement, use/reboot of a customer's server, a GPU run or teardown. Hardware failure evidence is retained; no permission is inferred from budget or an offline packet.

## M3 — implement the two configurable inference routes

**Outcome:** a customer's chosen route controls where inference bytes travel while preserving central admission and session ownership. Reuse opaque HTTP/WebSocket proxy and epoch-bound worker transport, with a new scoped gateway authority boundary.

**M3a: routing policy and client discovery.** Add durable customer/site/route policy, permitted gateway groups/worker pools, endpoint discovery and grant/policy binding. Preserve compatibility for existing hosted apps; a local policy cannot downgrade to the CLI's current API-origin default. Define policy updates for active sessions and version mismatch behavior before release.

**M3b: customer gateway identity and remote authority.** Register/join/renew/revoke gateways with scoped credentials and epochs. Add a narrow API/client for authoritative admission, ownership/route lookups, session lifecycle, connection confirmation, settlement and reconciliation. Keep authorization/quotas/reservations atomic at the existing authority. The API must not expose arbitrary directory records or operator powers.

**M3c: scoped worker paths and readiness.** Issue only approved gateway destinations; validate gateway-to-worker customer/site/route plus allocation incarnation. Probe reachability for the selected route; a different gateway's probe does not establish readiness. Carry certificate rotation/revocation and direct-versus-link routing through the same policy. Pin the selected session path instead of switching active payload without the defined policy.

**M3d: bounded operations and failure handling.** Apply idempotency, timeouts/backoff, reconciliation, lease self-fencing and usage reporting. Lost admission/settlement replies retain ownership uncertainty. Test partitions, expiry, gateway removal/restart, stale policy and dependency failures against the M0 outage contract. Publish customer-side install/network requirements and redacted diagnostics.

**Validation:** customer A gateway cannot use B's grant, worker, endpoint data or identity. Hosted ingress refuses a local-only policy, and local ingress refuses unauthorized routes. Missing endpoint, wrong/expired certificate, stale grant/policy, unavailable local gateway and WAN loss cannot bypass the approved route. Observe actual client → selected gateway → selected worker traffic for normal inference, warm-up, reconnect and errors. M4 must validate the real workload path; local transports or configuration strings alone cannot establish residency.

## M4 — qualify hosted management as a pilot product

**Outcome:** both accepted routing choices work through the normal customer journey on the supported profile, with a release and operating contract that a second person can follow.

Freeze source/release/image/model/runtime/profile and site configuration; record any differences from the last proven run. Walk an independent operator through install/enroll → deploy → useful inference → diagnostics/usage → rollout/rollback → drain/remove. Qualify each route separately under the selected concurrent load, duration, media/streaming shape and SLO; retain every offered request/session, failure, interruption and idle/startup resource cost.

Close the applicable inherited hosted failures: admission latency/tail, post-failover grants, gateway refusal/retry, artifact disk pressure/voice delivery, separate team identity and controller epoch/restart. Reuse the dated M0 and remediation evidence; do not mark a failure fixed because a source patch or local test exists. Scope each rerun to the accepted profile and claims.

Exercise control-plane DB recovery/failover, gateway/agent certificate rotation and revocation, platform/agent upgrade compatibility, bounded management outage and metering reconciliation. Restore authoritative state without admitting duplicate owners. Publish supported versions, capacity limits, customer-server maintenance policy, alerts, redacted support bundle and escalation/ownership runbooks.

**Exit gate:** a dated evidence matrix links each claimed behavior to exact live configuration and raw observation. Both routing profiles pass useful output, ownership/isolation, failure and operator checks. Approved customer/reference workload bounds and data policy are explicit. A customer-specific production offer waits for actual intake and acceptance; a reference qualification is not a promise for unidentified hardware.

## M5 — package the complete on-premises installation

**Outcome:** an operator can install the control plane, console, controller, gateways and required stateful services inside the customer environment using a supported versioned distribution.

Reuse M1 host setup and M3 routing/identity contracts. Provide secure defaults, persistent state, TLS and certificate trust, customer OIDC integration, registry/object-store adapters, secret/key custody and control-plane sizing. Inventory required versus optional analytics/monitoring/build/transport services. The local development Compose file and cloud startup scripts are inputs, not a supported production installer.

Define compatibility across API/controller/gateway/agent/CLI/SDK/schema versions, additive migration and rollback limits, interrupted upgrade recovery and active-session behavior. Produce signed/pinned release artifacts, SBOM/provenance and vulnerability maintenance policy. Supply install/preflight, operator identity/recovery access, observability and redacted diagnostic tooling.

Document backup sets and restore order for authoritative PostgreSQL, necessary keys/certificates, artifact/model metadata and required objects/configuration. Select and rehearse customer-approved RPO/RTO and authority/epoch recovery; database rollback must not resurrect valid stale owners. Packaging choice and HA topology remain driven by the intended customer/reference profile.

**Connectivity decision gate:** before promising internet-independent operation, inventory every runtime/install/update dependency and select the supported mode. Air gap may require internal identity, registry/images/helpers/model files, package/update bundles, CA/DNS/time, telemetry control and offline license behavior. Because the user left this open, neither internet access nor air-gap support is assumed. A disconnected requirement changes M5 work and M6 acceptance.

## M6 — qualify complete on-premises operation

**Outcome:** the complete customer-local stack reproduces useful model inference and safe lifecycle behavior through the ordinary CLI/API without relying on unapproved hosted services.

Repeat the selected M2 safety/fault cases and end-to-end workload acceptance against local control, gateways, identity, storage and keys. Have an independent operator perform a fresh install, upgrade, interrupted migration, restore and maintenance/drain sequence. Observe actual external connections and payload paths; verify the dependency inventory rather than relying on environment-variable values.

Test overload, disk exhaustion, identity/storage unavailability, revoked/expired certificates, local control/DB failure and hardware/agent/gateway restart at the level promised by the profile. A single GPU host does not establish host failover or HA. Demonstrate multi-host failure domains only if that guarantee is selected and the required physical hosts are available.

**Exit gate:** the supported install profile, required dependencies, measured SLO/capacity, recovery/availability limits, security/data boundary, operating ownership and version support are documented and reproduced. If air gap is selected, install/use/update with external routes disabled; otherwise state exactly which approved external services are required. Keep all failed/blocked rows visible.

## Customer-dependent decision gates

| Decision | Current state | Must be settled before |
|---|---|---|
| Actual customer hardware/OS/cluster and workload | No customer identified; proposed reference only | M2 hardware freeze and customer qualification |
| Whole server or exclusive GPU subset | Open | M1 supported ownership contract and M2 coexistence tests |
| Host trust/attestation and install privileges | Open technical proposal | M1 implementation contract |
| Local-route outage and route-change policy | Proposed central authority, bounded lease and no silent hosted fallback | M3 implementation contract and any availability claim |
| Weight/secret/log/metadata location and retention | Open; inference routing options already agreed | M3 data-boundary design and M4 acceptance |
| Semafore/customer operating roles and support access | Open | M1 operational contract, finalized before M4 |
| Concurrency, latency, duration, accepted session loss, availability | Customer-specific and open | M2/M4 profile freeze; no promises before measurement |
| Backup RPO/RTO and key custody | Open | Recovery acceptance in M4; M5/M6 customer installation |
| Connected versus disconnected operation | Explicitly left open by user | M5 dependency/packaging freeze and M6 connectivity claim |

The audit and roadmap are complete planning artifacts while these gates remain open. They are not an implementation-ready specification for every capability. Resolve the relevant gate before its implementation/qualification, rather than inventing customer answers or blocking unrelated preparation.

## Evidence, stop rules and release boundaries

Keep implementation, local proof, real GPU proof and customer acceptance separate in each milestone. Record exact sources, release/image/model/runtime pins, effective network/storage/identity settings, workload envelope, all outcomes and cleanup/retention. Prefer finite selected-path failures and accepted requirements to speculative expansion or test-count completion.

Stop rollout or quarantine affected capacity on identity/route mismatch, double ownership, unexplained GPU/device residue, isolation/data-boundary violation or an unconfirmed destructive operation. Retain evidence and customer assets. Do not broaden a support profile, silently reroute payload or erase failed rows to make a milestone pass.

No dates or fixed effort estimates are given: team capacity, exact hardware/workload, trust requirements and customer environment are unknown. M1/M2 hardware integration and M3 scoped gateway authority are the major first-release drivers; M5/M6 add distribution, backend compatibility and customer operations. Estimate after M0 contracts and a selected reference profile, then revise using observed blockers.

## Boundaries on expansion

Generic model/engine adapters, snapshot acceleration, arbitrary GPUs/OSes, fractional/MIG scheduling, Kubernetes/Slurm integration, distributed multi-host engines, WebRTC/UDP and broad cross-organization packing are not automatic prerequisites for the proposed reference path. They remain possible scope decisions, not silently excluded product goals. Tie any addition to a selected customer requirement or an observed failure and qualify its exact profile.

This roadmap introduces no runtime implementation, deployment, certificate, credential, customer access or resource authorization. Implementation requires an explicit request. Paid/cloud execution and customer-server actions still require their own concrete approvals and ownership controls.
