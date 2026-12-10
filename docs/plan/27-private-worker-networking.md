# Plan 27: private worker networking on Nebius (CORE-02d design note)

## Completion status

**2026-12-10 preparation:** [scoped IAM/egress proposal and dependency matrix](../verification/plan27-hardening-preparation-20261210.md).
Historical removals are kept separate from unverified current state. Fresh live inventory is
blocked on Nebius sign-in; no live changes or paid run. The trusted host needs metadata for
image-pull identity/enrollment while customer containers must remain isolated from it.

- [ ] Implementation Done
- [ ] Environment Testing Done

The ADR-120 link path and epoch-based gateway discovery are implemented. Private Nebius
profiles, destination-scoped egress policy resolution and the staging link endpoint are now built
and tested locally (2026-12-02). Fresh live inventory/IAM narrowing, final dependency addresses,
complete hosted probes and the approved private-worker run remain open.
[Local implementation and qualification](../verification/plan28-private-prep-20261202.md).

Status: **decided 2026-11-29: the user chose option B (workers dial out to the gateways)** as the
target. Design note written the same day at the user's choice ("design note first") for Plan 26
M3 / Plan 18 CORE-02d. Offline only: no cloud change, no paid run, no new authorization. ADR-120
(accepted 2026-11-29) specifies the worker connection; decisions 2 and 3 in section 5 are still open.

The control plane now delivers gateway link addresses with each epoch credential. Operators supply
the addresses through `SEMA_WORKER_LINK_GATEWAYS` on the API. Link-mode workers use the list
returned by join. [ADR-120 and local checks](../adr/0120-worker-dial-out-link.md).

## 1. Where we are

- Gateways run on AWS (the plan-23 bench topology is AWS eu-north-1 to Nebius eu-north1). They
  dial each bound replica over mutual TLS on worker port **18443**, with a certificate bound to
  `semaphore://allocation/{id}/epoch/{n}` (`pkg/ingress`). The worker ingress accepts only the
  gateway client certificate, checks the generation and forwards only to the loopback app port.
- Nebius workers have **public IPs**. Each run creates a security group
  (`infra/validation/staging_nebius.py:create_run_worker_group`) that admits TCP 18443 only from
  the gateways' public /32s and allows **all egress** (`0.0.0.0/0`, protocol ANY).
- A standing eu-north1 worker SG rule opens 18443 to `0.0.0.0/0`, and `nebius-controller-sa` has
  more group memberships than it needs (Q-009, queued, human approval).
- On EC2 the launcher already places workers on a private subnet with no public IP, one SG and
  IMDSv2 hop limit 1 (simulated only). Locally, prepared replicas run on an internal Docker
  network with default-deny egress (proven 2026-11-13).

CORE-02d asks for: a private subnet, mTLS bound to allocation/epoch/generation (done), forwarding
only to the declared port (done), default-deny workload egress (metadata, databases,
management, peer workers, internal DNS blocked), destination-scoped allowed egress, and the
assumption that the guest is compromised after running customer code.

The mTLS binding already makes a reachable 18443 hard to abuse. What a public address still
costs: the port is scanned and probed from the internet, any TLS or ingress bug is reachable
by anyone, and all-out egress lets compromised customer code reach anything.

## 2. Nebius facts that shape the options (live docs, read 2026-11-29)

The nebius MCP failed to connect on 2026-11-29; these come from docs.nebius.com.

1. **A VM with no public IP still reaches the internet.** Each network's default route table
   sends `0.0.0.0/0` to the *default egress gateway*. For a VM without a public address it
   rewrites the source to "a dynamic public IP address from a common pool shared between all
   projects in a region" (Routing overview). So no NAT VM is needed for egress, **but** the
   source IP is shared with other tenants: AWS cannot allowlist Nebius workers by IP, so every
   worker-to-platform call must authenticate cryptographically. It already does (epoch credential,
   mTLS).
2. **Route tables can cut egress at the network layer.** A custom route table attached to the
   worker subnet with no `0.0.0.0/0` route means traffic to public addresses "is discarded";
   with all routes removed, resources "can only communicate with other resources within their
   network". Routes can point at an allocation (a VM) as the next hop, which is how a custom NAT
   or egress proxy VM works (it must sit on its own subnet to avoid routing loops).
3. **Security groups** filter ingress and egress per VM (already used).
4. **Site-to-site VPN is not a managed service.** "Nebius VPN Gateway" is "an open-source,
   VM-based IPsec gateway provided by Nebius Professional Services": strongSwan IKEv2, BGP via
   FRRouting, active/passive HA, with a peer-config importer for AWS Site-to-Site VPN. WireGuard is
   not mentioned. Throughput, pricing and limits are not stated on the page.

Not verified (would need a live read): Nebius egress SG rules by FQDN (assume CIDR only), a
private endpoint for the Nebius registry and object store (assume public endpoints), and the
AWS eu-north-1 to Nebius eu-north1 RTT (the 2026-11-25 CPU probe failed before measuring it).

## 3. Options

### A. Site-to-site VPN, AWS VPC to Nebius network

Workers get no public IP. The worker SG admits 18443 only from the AWS gateway subnet CIDR over
the tunnel. Nebius side: an active/passive pair of strongSwan/FRR VMs (Nebius VPN Gateway). AWS
side: a Virtual Private Gateway or Transit Gateway with Site-to-Site VPN (two tunnels).

- **For:** no change to the session path or code: gateways keep dialing 18443, now on private
  addresses. Familiar pattern. Also gives the control plane a private path for other traffic.
- **Against:** we run and patch the VPN VMs, and their HA is ours: an active/passive failover
  or rekey drops in-flight sessions. All Nebius session bytes pass through one VM pair, so
  their NIC and CPU cap fleet throughput (not stated; would need measuring). IPsec overhead lowers
  MTU. It is per provider: every new GPU cloud (Plan 26 M4 capacity resilience: fallback across
  type/region/provider) needs its own tunnel, CIDR plan and HA pair. Standing costs: AWS VPN
  connection-hours plus two always-on VMs.
- **Compromised-guest view:** the tunnel puts workers inside a routed path to the AWS VPC. The
  AWS side needs strict SG and NACL rules, or one bad worker can probe the gateway subnet and
  more.

### B. Workers dial out to the gateways (no inbound port)

Workers get no public IP and **no ingress rule at all**. At epoch start the worker agent opens a
long-lived mTLS connection *outbound* to the gateway fleet's public worker endpoint. The gateway
carries sessions to that replica over the connection (HTTP/2 streams or a small stream
multiplexer). Identity is unchanged: the worker presents its epoch certificate, the gateway
checks allocation, epoch and generation exactly as the ingress does today, with the roles
reversed only at TCP level.

- **For:** nothing inbound on any worker, on any provider. The same design works on AWS,
  Nebius and any later GPU cloud with only outbound HTTPS, which fits multi-provider capacity.
  No VPN VMs, no CIDR planning, no shared-throughput VM. The connection is set up before the
  first session, so it **removes the per-session mTLS dial** that plan 24 estimated as part of the
  62 ms TTFT overhead (a pre-dialed path; LiveKit's agent workers work the same way, plan 24a).
  The egress allowlist gets simpler: gateway worker endpoint, registry, object store, control
  plane.
- **Against:** the most new code. A worker-to-gateway connection protocol and multiplexer,
  reconnect with backoff, and session routing: a pinned session must land on a gateway that
  holds that replica's connection. Simplest: each worker connects to every gateway (the fleet is
  small: 2 to a few) and the directory records which gateways hold a live connection. Losing a
  connection affects that replica's sessions the way losing the dial does today (Q-008 accepts
  in-flight loss on worker kill). Head-of-line blocking on one TCP connection matters only for
  multi-slot replicas and can be avoided with one connection per slot. Gateways need a public
  worker-facing listener (separate port and CA role from customer traffic).
- **Compromised-guest view:** best of the three. The guest can reach only the allowlisted
  outbound destinations, and the gateway accepts only that epoch's identity.

### C. Gateways inside Nebius

Run a gateway fleet on the Nebius network next to the workers. Workers get no public IP; their
SG admits 18443 only from the gateway subnet. Customers connect to a Nebius-hosted public edge.

- **For:** shortest session data path when the customer is near Nebius. No cross-cloud hop
  for session bytes. Standard private-subnet pattern inside one cloud.
- **Against:** the gateway admits sessions against PostgreSQL on AWS: about **6 database round
  trips per admission** cross-cloud until plan 25 D1 (one-function admission) lands. RTT is
  unmeasured; even a few ms each lands on every connect. It doubles the edge: a second public
  edge, certificates, DNS and DDoS posture on Nebius, plus a gateway fleet per provider. Gateway
  credentials (DB access, ingress CA client cert) now live on a second cloud.
- **Compromised-guest view:** like today, but workers can now reach the gateway subnet
  privately, so gateway hosts need their own SG discipline.

### Comparison

| | A. VPN | B. Dial-out | C. Gateways in Nebius |
|---|---|---|---|
| Inbound port on workers | private only | **none** | private only |
| New platform code | little | **most** (connection, multiplexer, routing) | moderate (deploy, edge) |
| New infrastructure | VPN VM pair + AWS VPN | none | gateway fleet + public edge on Nebius |
| Generalizes to another GPU cloud | new tunnel each | **yes, unchanged** | new fleet each |
| Session latency | + IPsec hop | **removes per-session dial** | best data path; admission +6 cross-cloud RTT until D1 |
| Ops burden | VPN HA, rekeys | reconnect logic | second edge |
| Failure blast radius | VPN failover drops all Nebius sessions | one connection = one replica | Nebius gateway loss |

## 4. Recommendation

**B (worker dial-out) as the target, with hardening shipped first, since it is needed under
every option.**

1. **Now, any option (Q-009 + egress):** after a read-only inventory and the user's approval,
   remove the standing `0.0.0.0/0:18443` rule and narrow `nebius-controller-sa`. Replace the run
   group's all-out egress with an allowlist: control plane API, registry, object store, and the
   gateways. Add a custom route table on the worker subnet if SG CIDR egress rules alone cannot
   express it. Block the metadata address and the subnet's own range except the gateway path.
   This is mostly an edit to `create_run_worker_group` plus a one-time inventory and change.
2. **Then B, local first:** an ADR for the worker connection protocol (identity, multiplexing,
   reconnect, gateway selection, directory record of live connections). Build and prove it on
   the local stack and the kill and recycle suites. Keep the 18443 dial path behind a flag until
   B passes, then launch Nebius workers with no public IP.
3. **Hosted proof (paid, approval):** one Nebius worker with no public IP and no ingress rule
   serves a session through an AWS gateway. Egress to a non-allowlisted destination fails, and
   TTFT is measured against the Phase 2 baseline.

Why not A: it adds a stateful network appliance we must make highly available, it caps
throughput through two VMs, and it has to be rebuilt for every provider, which works against
M4 capacity resilience. Why not C now: cross-cloud admission round trips and a second public
edge. Revisit C after plan 25 D1, when the latency to customers near Nebius is worth it.

## 5. Decisions for the user

1. ~~Accept B as the target (or choose A or C).~~ **Decided 2026-11-29: B.**
2. Approve starting step 1: the read-only Nebius inventory for Q-009 (no change). The change
   itself is a separate approval.
   **2026-12-01:** inventory and the first two changes were separately approved.
   The standing world-open worker rule and controller tenant editors membership
   were removed and read back. Project admin remains; worker tenant editors
   membership and egress allowlisting remain open. See
   [the scoped evidence](../verification/plan28-q009-inventory-20261201.md).
3. Confirm the egress allowlist destinations (control plane, registry, object store, gateways).
   Anything else a customer app needs (model downloads, third-party APIs) becomes a declared,
   destination-scoped app-spec field, not a default.
