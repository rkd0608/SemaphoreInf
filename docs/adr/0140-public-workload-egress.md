# ADR-140 — Apps reach the public internet by default

Status — accepted by the user, 2026-12-16. Built; not yet verified on a hosted worker.
Revises the egress part of ADR-069 (CORE-02d, "default-deny workload egress").

## Context

Until now every app container ran on an internal Docker network with no route out and DNS pinned
to its own loopback. That protected the worker's cloud credentials, our internal network and our
IP reputation, and it was simple to prove. It also broke ordinary workloads: calling an LLM API,
fetching a URL, or one Semafore app calling another. Reality Quest's game server, which calls
its vision, TTS and ASR apps through the public gateway, could not run on Semafore at all.

Modal, Cloud Run, Lambda, Replicate, Baseten and RunPod allow outbound internet by default and
block the internal ranges instead; Modal makes full lockdown opt-in.

## Decision

1. **Default: public internet.** A replica's network is a normal bridge with a known interface
   name. Before the app starts, the agent installs one host firewall chain for that bridge,
   hooked into `DOCKER-USER`, that drops every non-public destination: link-local (all cloud
   metadata endpoints), private, shared (100.64/10), loopback, reserved, documentation and
   multicast ranges. That covers our VPC, API, database, the Nebius internal network and other
   replicas' bridges. `INPUT` from the bridge is dropped, so the host itself is unreachable on
   any address. IPv6 from the bridge is dropped. The replica resolves names through public
   resolvers (1.1.1.1, 8.8.8.8), since the host's resolvers sit on blocked addresses.
2. **Abuse limits.** Outbound SMTP (port 25) and the worker ingress and link ports (18443,
   18444) are dropped to every address. Per replica, new outbound connections are limited to 50
   per second (burst 200), UDP to 2,000 packets per second (burst 4,000) and ICMP to 10 per
   second. App containers already drop `NET_RAW`, so they cannot send raw or spoofed packets.
   An agent that restarts removes the chains of the networks it reaps.
3. **Opt-in lockdown.** An app spec may set `"network": "none"`: the original internal network,
   no route out, DNS confined. `"internet"` is the explicit default.
4. **Fail closed.** If any rule cannot be installed or verified, the replica does not start. The
   placement receipt checks the bridge name and every rule before the forwarder starts.
5. Inbound access is unchanged: the loopback forwarder is still the only way in.

## Consequences

- Apps can call other Semafore apps through the gateway, external APIs and model hubs.
- Our IPs now carry customer traffic. Follow-ups from the security review: a bandwidth cap
  (tc) and per-org outbound accounting, abuse monitoring, re-verifying the chain on health
  ticks (a firewall reload would drop it silently), and an allowlist form of `network`.
- AWS CPU workers share the services' NAT address. Worker ingress requires a gateway client
  certificate, so the shared address grants nothing; the port drops above add a layer.
- AWS CPU workers now boot stock Amazon Linux 2023 with outbound HTTPS through the NAT, so they
  install Docker and download the agent at boot, like Nebius workers; app containers remain
  behind the firewall above.
- The rules need a hosted check on a real worker (metadata, VPC, host and peer addresses
  refused; a public HTTPS fetch and an app-to-app call succeed) before this is called verified.
