# Customer GPU and on-premises deployment readiness audit

December 15, 2026. Source and retained-evidence review only; this is not a live hardware qualification or production security certification.

This source and evidence audit covers both deployment models selected by the user on December 15, 2026. Semafore has reusable host, allocation and session foundations, but neither customer-owned GPU enrollment nor a complete on-premises distribution is qualified for production.

## Evidence boundary

Reviewed the current platform checkout, context and accepted contracts, host enrollment/startup/runtime sources, outbound worker links, local infrastructure, and dated verification reports. Baseline Git HEAD: `d832bf16489f2f083ff7d3b8908884b8ef4241fc`; retained-host changes were also present as modified/untracked files. Findings about those changes apply to this working tree, not an installed release.

**Newer source update, December 15, 2026:** reviewed retained-host registration now has local implementation via `Store.RegisterReviewedHost`, optional `retained_hosts` controller configuration and an offline `retained-host-qualification` command. This supersedes the earlier absence of a usable reviewed-host registration path. The wrapper still uses Nebius-specific independent observation; it is not a generic bare-metal registration endpoint or customer installer. The preparation packet explicitly leaves all GPU/isolation/restart rows pending. No live registration, host installation or GPU result is established. Source: `docs/verification/retained-host-registration-20261215.md`, `cmd/sema-app/host_registration.go`, `cmd/sema-app/host_qualification.go` and `pkg/directory/appdir/host_registration.go`.

This was a read-only source/evidence review. No customer server was inspected, no new tests were run, and no infrastructure, GPU, deployment or implementation work occurred. A production security assessment and customer-specific hardware/network audit remain separate acceptance work. Older context summaries were checked against the more specific December 12–15 reports.

## Deployment boundaries

| Boundary | Hosted management with customer GPUs | Complete on-premises installation |
|---|---|---|
| API, console, scheduler and authoritative database | Semafore operated | Customer environment |
| GPU agent and application containers | Customer servers | Customer servers |
| Inference ingress | Both hosted gateways and customer-local gateways required, configurable per customer; local deployment/authorization design and both-route qualification remain work | Customer-side gateway/edge and internal or customer-approved DNS |
| Images, model artifacts and secrets | Decide permitted storage locations and transfer paths | Customer registry/object storage and local secret/key custody |
| Identity, PKI and monitoring | Hosted services plus customer host trust | Customer IdP, certificates, metrics and operator access |
| Disconnection | Hosted dependencies constrain admission and management | Internet independence requires closing every external dependency |

**Accepted inference routing scope, December 15, 2026:** hosted management must support both hosted and customer-local inference routes, configurable per customer. Hosted gateway forwarding has existing source foundations; the supported customer-local gateway distribution, authorization path and qualification remain to be designed. Customer-owned compute alone does not establish local inference, artifact, secret, log or metadata residency.

The local route must be evaluated with hosted session/admission authority and its outage behavior; it does not establish offline admission. A proposed safety rule is to refuse an unavailable customer-local route rather than silently send payloads through hosted ingress. This is a proposal for design review, not a new implementation claim. Artifact/secret/log/metadata residency, retention and route-change behavior remain open.

## Shared readiness gaps

| Area | Implemented or evidenced today | Work needed for a supported customer deployment |
|---|---|---|
| Host ownership | `HostPoolProvider` separates physical capacity from workload allocation; workload release does not terminate its VM. | Introduce a customer-owned host profile and explicit ownership rules. Registration, drain, removal and uninstall must preserve customer machines and unrelated data. Never attach cloud termination policy to customer hardware. |
| Enrollment and trust | Profile-specific verifier interface, challenge redemption, host/allocation credentials and inventory binding exist. Production startup currently wires the opt-in Nebius observer. | Build a customer registration/approval workflow and verifier appropriate to customer-administered machines. Bind organization/site, host identity, pinned software, GPU inventory and policy; support revocation, rotation, replacement and drift. Select trust assumptions explicitly. Cloud API proof cannot be assumed on bare metal, and self-reported inventory alone does not prove a secure host. TPM-based attestation is a possible future option, not an automatic prerequisite. |
| Bootstrap | Nebius preparation verifies binary/configuration digests, writes private state and supplies a systemd supervisor. | Produce a repeatable install/preflight/uninstall path. Existing bootstrap assumes Docker, user namespace remapping, pinned binaries and a qualified GPU/CDI stack already exist; it adds no generic registration CLI and performs no installation. |
| Hardware compatibility | Whole GPU UUID reservation, frozen GPU profiles and effective-device checks exist. | Qualify a supported matrix for CPU architecture, Linux distribution/kernel, cgroup version, container engine, driver, toolkit/CDI, GPU model/count/VRAM and app image. Add disk and management reserve checks, driver/GPU health and drift handling. Record interconnect/NUMA constraints where a selected multi-GPU model needs them. No blanket AMD, MIG, fractional GPU or distributed multi-host support follows from generic labels. |
| Shared customer use | First enrollment checks reserved GPUs for no compute processes and bounded idle memory. | Decide whether Semafore owns the whole server or an exclusive GPU subset. Define how CPU/RAM/disk/NIC budgets and external processes are coordinated. A second uncoordinated scheduler cannot safely own the same devices. Existing Kubernetes/Slurm integration needs its own design. |
| Scheduling and lifecycle | Durable host/assignment epochs, aggregate resource reservations, host loss fencing and quarantine exist in local source/tests. | Prove behavior on customer hardware under agent/controller restart, reboot, partition, duplicate dispatch, lost replies, stale authority and operator intervention. Hold capacity until execution is independently confirmed stopped; never promise transparent session migration. |
| Isolation and cleanup | Linux CPU rehearsal exercised cgroups, UID remapping, separate allocation networks, read-only roots, fresh identities and cleanup. | Run actual GPU device isolation, artifact/secret mounting, sibling access and network tests. Verify GPU process/memory baseline and cleanup after healthy/failed stop, and one allocation recycling while its sibling serves. The CPU rehearsal used fixture identity and no artifact/secret payload. |
| Network and ingress | Workers can open epoch-bound TLS 1.3 links to gateways without inbound worker ports; opaque HTTP/WebSocket forwarding exists. | Qualify firewall rules, private routes, DNS, certificate trust, proxies, MTU/bandwidth, stream limits and reconnect behavior. Test blocked/expired trust and partitions. Choose local gateways if the data boundary demands it. Do not infer HTTP proxy support or WebRTC/UDP support on this class from outbound TCP links. |
| App compatibility | Container/spec, immutable revisions, session pinning, readiness/warm-up and declared capacity can be reused. | Choose a real initial model with a supported transport and footprint. The current retained/shared-host class excludes external-egress workloads, WebRTC/UDP, detachable caches, cross-org packing, fractional GPUs and distributed multi-host engines. Extend only where the selected customer requirement demands it. |
| Artifacts, registry and cache | Configurable HTTPS S3 endpoint and placement stores, digest-pinned images and verified artifact delivery foundations exist. | Qualify each supported customer registry/store, authentication/CA, expiring grants, immutable/versioned writes, transfer/resume limits, capacity, retention and garbage collection. Prove large-model delivery and interrupted transfers. Safe verified weight/image cache reuse remains separate from deleting private allocation roots. |
| Secrets and keys | Configurable OIDC issuer/client/origins and organization secret protection exist; inspected startup has optional KMS sealing. | Qualify customer IdP, RBAC/group mapping, service identities, private CA, recovery access, key rotation and backup. Decide custody and vault/HSM requirements. A customer host administrator belongs in the trusted computing base unless stronger isolation is designed and proved. |
| Metering and capacity | Session accounting and host versus workload accounting boundaries exist. | Report customer-owned capacity, idle/reserved/quarantined GPUs and orchestration usage without assigning provider rental charges incorrectly. Settle licensing/billing treatment separately from the technical usage record. |

Primary repository evidence: `pkg/directory/appdir/host_pool_provider.go:27`, `pkg/appapi/host_enrollment.go:21`, `cmd/sema-app/durable.go:691–775`, `cmd/sema-app/shared_worker.go:171–242`, `pkg/workerlink/gateway.go:1`, `pkg/workerlink/worker.go:277`, `docs/verification/warm-host-linux-20261214.md`, `docs/verification/nebius-retained-host-20261215.md`, and `docs/verification/shared-host-runtime-20261212.md:172–181`.

## Additional work for complete on-premises operation

| Area | Readiness requirement and evidence limit |
|---|---|
| Product distribution | A supported, versioned installation for API/console, controller, gateways, migrations, agents and required data services. Choose packaging from customer requirements; Kubernetes is not required merely to run on-premises. Existing cloud boot scripts and the local stack are useful inputs, not a customer distribution. |
| Secure service defaults | TLS, explicit operator authentication, least privilege, filesystem ownership, persistent volumes and network policy. `infra/localstack/compose.yml` binds to loopback, enables anonymous Grafana and runs privileged cAdvisor; those development choices need explicit production treatment. |
| Dependency contract | PostgreSQL is authoritative. Inventory which chosen features require object storage, registry, analytics, monitoring, identity and secret services. Separate required services from optional analytics/transport/build features; do not ship every development dependency automatically. |
| Installation sizing | Publish measured control-plane CPU/RAM/storage, connection budgets, artifact scratch and registry capacity, host management reserve and network requirements for a stated session/GPU count. Nominal GPU count is insufficient to size large model delivery and storage. |
| Upgrades and compatibility | Define compatible control-plane, agent, CLI, SDK, schema and container versions. Exercise install, upgrade, interrupted migration, rolling agent changes and rollback boundaries while preserving active-session ownership. App revision rollback does not prove platform/database rollback. |
| Supply chain | Signed releases, checksums, SBOM, dependency/model provenance, vulnerability response and artifact retention for supported versions. Customer GPU drivers and helper images must be part of the release inventory. Existing public CLI checksum/install proof does not establish this platform distribution. |
| Backup and recovery | Customer-approved RPO/RTO; backup and rehearse authoritative DB plus required keys, artifacts and configuration. Establish restore order, ownership/epoch treatment, revocation and session-loss semantics. Restoring a database alone must not create two active owners. |
| Availability and operations | Choose the promised failure domains and availability before designing HA. One GPU server cannot prove host failover. Add readiness checks, alerts for stale/quarantined capacity, disk pressure and GPU errors, audit records, redacted support bundles, drain/maintenance and capacity expansion runbooks. |
| Support boundary | Name the operators for hardware, OS/driver, platform, database and apps; escalation/access process, supported versions, maintenance policy and incident responsibility. Remote support and telemetry need an explicit customer data policy. |
| Air gap | Produce a complete offline dependency inventory and install/update bundle if required. Include IdP, registry and helpers, model files, packages, CA chains, DNS/time and any runtime downloads. Prove installation, useful inference, license behavior and updates with external routes disabled. Connected self-hosting does not establish this capability. |

Repository anchors: `infra/localstack/compose.yml`, `infra/staging/service-bootstrap.sh`, `docs/plan/18-platform-blueprint.md` (operations, staging and QA-01), and `cmd/sema-app/durable.go`. OIDC and object-store configuration seams are evidence of flexibility, not qualification of every enterprise backend.

## Inherited production gates

The December 14 hosted M0 report records useful hosted echo/LLM and soak results, but P8 latency, post-failover grant issuance and a gateway refusal failed; voice delivery reached ENOSPC. Team identity and controller restart need valid reruns. December 14–15 local fixes and tests do not close those hosted gates. A customer release must carry the applicable failures into its own acceptance matrix.

Source: `docs/verification/m0-campaign-20261214.md`, `docs/verification/post-m0-remediation-20261214.md`, `docs/verification/post-m0-admission-20261214.md`, and the latest entries in `docs/context/STATUS.md`. Cold-start/cache/snapshot targets also remain unqualified. None is a basis for promising customer latency, density, availability or recovery.

## Proposed path and acceptance gates

**Accepted product priority, December 15, 2026:** hosted management of customer GPUs first, including both customer-configurable inference routes; complete on-premises installation second. The technical work and acceptance gates below remain a planning proposal. This is not implementation authorization or a delivery estimate.

1. **Fix the deployment contract.** Choose connectivity, data residency, operator responsibilities, supported hardware/OS/runtime, first app and recovery/availability expectations for each model. Deliver a customer/site acceptance sheet and a dependency/data-flow inventory.

2. **Prove the common customer-host path.** One organization, one pre-provisioned Linux NVIDIA server, a dedicated whole GPU and one pinned HTTP/WebSocket model. Add the approved registration/bootstrap boundary, retain the existing host/allocation/session contracts and produce useful model output through the ordinary CLI/API.

3. **Qualify safety and operations on that server.** Exercise real artifacts/secrets, CPU/memory/disk/device limits, sibling isolation where sharing is claimed, stale identities, partition/restart, uncertain stop, cleanup, drain and removal. No duplicate GPU assignment or reuse before confirmed cleanup; a host loss must report the supported session-loss behavior.

4. **Qualify hosted management with both customer-selected inference routes.** Verify useful model output through hosted and customer-local gateways separately, preserving hosted authorization and session ownership. Test firewall/CA behavior, payload and artifact locations, certificate renewal/revocation, network loss, operator visibility and customer-owned capacity reporting. Verify the configured data boundary. Define and test route changes and failure behavior; a proposed local policy refuses instead of silently forwarding payload through a hosted route.

5. **Qualify the full on-premises distribution.** Repeat the same workload with customer-local management, ingress, identity, storage and keys. Add clean install, supported upgrades, interrupted migration, backup/restore, monitoring and customer-operator exercises. Prove external dependencies match the agreed connectivity contract.

6. **Expand through evidence.** Add another customer-like server/profile or independent app to test repeatability. Introduce HA, Kubernetes/Slurm, AMD/MIG, WebRTC or air gap only when selected scope requires it; each needs its own contract and evidence.

Both models reuse the common host foundation in steps 1–3. The user selected hosted management first (including both inference routes), followed by the complete on-premises installation. A proposed reference pilot reuses Docker/systemd and pre-provisioned capacity; automatic hardware acquisition, custom model adapters and snapshot acceleration are unnecessary prerequisites unless the selected workload requires them.

## Required acceptance evidence

| Claim | Minimum observable pass condition |
|---|---|
| Intended customer host | Approved identity enrolls; foreign, revoked, stale or drifted host cannot receive assignments. |
| Useful deployment | Normal customer CLI/API delivers pinned images/artifacts and actual model output at agreed concurrency and latency. |
| Safe device ownership | Effective devices match assigned UUIDs; competing assignments and stale starts refuse; outside use is detected or contractually excluded. |
| Isolation and release | Artifact/secret/sibling/network probes pass on actual Linux/GPU; cleanup is independently observed before reuse. |
| Failure behavior | Host/agent/controller restart, partitions and ambiguous replies do not create duplicate ownership or silent session reset. |
| Customer asset preservation | Drain/remove/uninstall affect only owned workloads and platform files; the customer's server and unrelated data remain. |
| Operational installation | Independent operator follows install, diagnosis, maintenance, upgrade and restore runbooks with observable results. |
| Private or offline operation | Network capture/dependency inventory and blocked-egress exercises match the chosen data/connectivity contract. |
| Repeatability | A fresh customer-like installation reproduces the result on the supported profile; unsupported profiles fail with useful diagnostics. |

## Current primary-source checks

NVIDIA requires a supported platform and GPU driver for its container toolkit. Its installation guide also documents a systemd cgroup reload issue that can remove GPU access. Include reload/restart behavior in the exact runtime qualification instead of treating an initial `nvidia-smi` success as sufficient. [NVIDIA installation guide](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html).

CDI specification refresh has lifecycle and configuration limits, including MIG reconfiguration handling. Device inventory must be revalidated after relevant changes. This does not propose MIG support for the first Semafore profile. [NVIDIA CDI guide](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/cdi-support.html).

CUDA compatibility depends on the toolkit/driver combination and has feature caveats. Freeze the selected app/runtime/driver combination and test it; do not use a general compatibility table as Semafore qualification. [NVIDIA CUDA compatibility](https://docs.nvidia.com/deploy/cuda-compatibility/latest/minor-version-compatibility.html). These mutable sources were checked December 15, 2026; no package version was selected or installed.

## Open decisions

- **Connectivity explicitly left open** (user, December 15, 2026): connected versus fully disconnected operation is undecided. Keep both sets of readiness requirements visible. Resolve from the first customer's network/security constraints before freezing dependencies, packaging and acceptance. No connected-first or air-gap-first launch decision has been made.

- Inference inputs/outputs have two required routing options, configurable per customer. Remaining data choices: permitted locations and retention for weights, application secrets, logs, control/usage metadata, and any support diagnostics; approved route-change and failure behavior.

- Who operates each deployment model, and what access can Semafore support staff receive?

- **No customer environment identified** (user, December 15, 2026): actual GPU/server/OS, cluster and workload remain open for customer intake. Use a proposed reference environment to structure planning; no hardware or Kubernetes/Slurm support commitment is implied.

- What workload, concurrency, latency, availability, RPO/RTO and session-loss behavior does the first customer require?

No calendar estimate is justified until these choices and a real hardware/workload profile are known.

## Targeted finding: scoped customer-local gateway control

Follow-up source review for the accepted two-route requirement found a new trust boundary. The durable gateway currently takes a concrete `*appdir.Store` and requires `SEMA_APP_DSN`; only the agent has the remote `--control-url` path. `GatewayConfig` serves every app in its registry. This gateway cannot be distributed to customers with shared hosted database credentials as a supported local edge.

| Existing behavior | Evidence | Required design work |
|---|---|---|
| Direct directory/database authority | `cmd/sema-app/durable.go:147–165,1051–1080`; `pkg/directory/appdir/gateway.go:20–25` | Narrow remote gateway authority API/client with bounded admission, renewal, session lifecycle and settlement operations; preserve atomic authoritative admission. |
| Common gateway certificate identity | `pkg/ingress/ingress.go:26–31,122–132` | Bind gateway registration/credentials to customer, site and permitted routes/apps; enforce scope at workers, not merely live allocation epoch. |
| One operator gateway destination list | `pkg/appapi/worker_enrollment.go:118–129,309`; `cmd/sema-app/worker_link.go:54–80` | Return only the approved gateway destinations for the worker's route domain and verify gateway-to-worker authorization. |
| Grants bind org/app and generic audience | `pkg/directory/appdir/session_grants.go:21–25,123–129,165–174` | Route-bound authorization; reject another customer's gateway and a disallowed hosted/local route. |
| CLI defaults to API origin | `cmd/sema-app/connect.go:185–198,268` | Authoritative endpoint discovery bound to policy; absent or stale local route must not silently send payload to hosted ingress. |
| Reachability result stored on replica | `pkg/directory/appdir/gateway_probe.go:175–221` | Readiness valid for the selected gateway group/site. Hosted reachability cannot establish a local customer's route. |
| Worker opens consult control state | `pkg/appapi/worker_readiness.go:264–283` | Document WAN control dependency even when payload remains local. |
| Existing gateway self-fencing on lease loss | `pkg/directory/appdir/gateway.go:562–601,661–681` | Preserve bounded authority during partitions or explicitly design a separately qualified local delegation scheme. |

**Proposed control flow:** register a scoped gateway installation; connect it to hosted control with narrow credentials; discover the approved inference endpoint; redeem a route-bound grant through hosted atomic admission; reach only an authorized, site-ready allocation; report session lifecycle and usage through idempotent scoped operations. Worker destinations and certificate rotation retain the same policy scope. Existing opaque HTTP/WebSocket proxy interfaces and epoch-bound links can be reused.

**Proposed partition behavior:** new admissions require hosted control connectivity; active sessions continue only within valid lease authority and then close explicitly if authority is lost. Unconfirmed admissions/settlements retain durable uncertainty until reconciliation. Do not silently switch customer-local traffic to hosted ingress. Long autonomous disconnected operation needs a separate authority/delegation design. These are proposals, not accepted outage guarantees or implementation.

**Additional acceptance cases:** customer A cannot use customer B's grants, workers, gateway identity or route data; hosted ingress refuses a local-only policy; missing endpoint, stale route policy, DNS failure, certificate failure and WAN outage never bypass the chosen boundary; restart/rotation and lost replies do not double-admit or free capacity early. Observe actual network paths for normal inference, warm-up, errors and reconnect.

## Reference environment and customer intake

**No customer environment identified** (user decision, December 15, 2026). Preserve the actual OS/GPU/runtime, existing cluster and workload as open. Use the proposed standalone Linux/NVIDIA Docker/systemd reference only to structure readiness work; it is not a customer hardware selection, cluster exclusion or compute authorization.

Before a pilot, intake must freeze exact hardware/runtime/model pins, available GPU ownership, operators and access, identity/storage/key backends, data classes and retention, connectivity, concurrency/latency, availability, RPO/RTO and accepted session loss. The reference assessment can proceed before these answers; customer-specific support and production qualification cannot.

## Plan and supporting records

- [Full staged deployment plan](../plan/36-customer-gpu-and-onprem-deployment.md).
- [Reviewed retained-host registration and qualification preparation](retained-host-registration-20261215.md).
- [Nebius retained-host observer/bootstrap](nebius-retained-host-20261215.md).
- [Actual local Linux CPU rehearsal and proof limits](warm-host-linux-20261214.md).
- [Shared-host runtime and class restrictions](shared-host-runtime-20261212.md).
- [Hosted M0 results and retained failures](m0-campaign-20261214.md).

The shared planning counterparts are the [brief](https://chatgpt.com/space/page_5613c1178cf48191a9f3a0b3f9521b5c), [audit](https://chatgpt.com/space/page_2c019da157f88191b0580e50bd0d4284) and [roadmap](https://chatgpt.com/space/page_43ff70df9d408191b7a2908077869702). Planning material does not alter the accepted source/runtime proof boundaries or authorize implementation.

## Source identity snapshot

Selected source/evidence SHA-256 values captured during documentation preparation at 2026-12-15T16:56:21.343839+00:00. These identify the inspected working tree; they do not identify an installed release. Recheck changed sources before implementation or qualification.

| Repository path | SHA-256 |
|---|---|
| `docs/verification/retained-host-registration-20261215.md` | `32cab7340850c9327d8676171956cdd644d50765bde72a6d68539837ea3b58a7` |
| `docs/verification/nebius-retained-host-20261215.md` | `4986c45a0a9bb64604e6478fdaa11dff50893454b22097005841cedfcc788e67` |
| `docs/verification/warm-host-linux-20261214.md` | `82f33fe201eae002630f18cc8f87454d919462a6662c7284f8f587d56a3454b4` |
| `docs/verification/shared-host-runtime-20261212.md` | `ea605fa6da0b06c73cee5fd97c8ac5df5acf16503547d25c698864d09df3147d` |
| `docs/verification/m0-campaign-20261214.md` | `e9bc9747170ba830ff67e448189c342c6c03eb0e9d02ec31766efc56a8a5f2ea` |
| `pkg/appapi/host_enrollment.go` | `ad167b4f38f579140e65bf10191b620b56935821bc9df91a39f7fd47046a3642` |
| `pkg/directory/appdir/host_pool_provider.go` | `3e7b2a43ca0d5f2bb7bd50c43c089f03b116b348e284d6cf4953e4bccb739364` |
| `pkg/directory/appdir/host_registration.go` | `45ffb667a829560fa4d6b0c0584ccf38963e26f0f023344338f1bb184191aaa1` |
| `cmd/sema-app/host_registration.go` | `95c5f3a7b8fe6c01fbaa36358fc85078cdd761bf3b4e10763ed4818792b73670` |
| `cmd/sema-app/host_qualification.go` | `bf3f1a72c6ee538f04f15112e93a94f64e1c96890ec55c77a66543fa967df565` |
| `cmd/sema-app/durable.go` | `0d343cc45f76d0a1ce842c7fdf289fe7e9c424b4a01b43be0c0a24303c5137ec` |
| `cmd/sema-app/shared_worker.go` | `01ad912df3b9b34bf70eb8f059d4071cffe195fef26e62cb2d53bb11e37c06bb` |
| `pkg/workerlink/gateway.go` | `9f330efd9f8113c12db5e20b8fcfaeab6bba02e1ea81207664158f3c83307106` |
| `pkg/workerlink/worker.go` | `4fe1ddeec45e1b11d15c403a8fe7e52d8f317a870b2cb66cf1b9a0810cbd9e1e` |
| `infra/localstack/compose.yml` | `a357d817614be4deaf7ddbc646cb2153ffccdd71b82652950dd5014c913b3f96` |
