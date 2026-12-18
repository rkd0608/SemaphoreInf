# ADR-100 — One control plane, regional edges, providers behind adapters

Accepted, 2026-11-19 (user decision, [Plan 22](../plan/22-mvp-backend-and-providers.md)).
Builds on [ADR-082](0082-machine-provider-boundary.md) (machine provider boundary) and
[ADR-088](0088-nebius-second-provider.md) (Nebius as the second provider).

## Context

The MVP runs GPU workers on AWS and on Nebius, and more providers will follow. The question is
how the pieces connect so that it scales without becoming several platforms that must agree.
Modal's public description is one platform-owned control plane and scheduler with capacity
pooled from several clouds and regions (ADR-082 cites the sources); a customer never chooses a
cloud. Running a full copy of the stack per cloud would mean several databases, consoles and
billing systems to keep consistent.

## Decision

**Three layers.**

| Layer | What | Where | How many |
| --- | --- | --- | --- |
| Control plane | API, controller, PostgreSQL (state, admission, usage), ClickHouse (time series, ADR-101), console, billing | One home region (AWS `eu-north-1`; corrected 2026-12-17, prod and stage run there, see `infra/terraform/envs/*/main.tf`) | One, made highly available in place |
| Regional edge | Durable gateways and a TURN relay | Next to each GPU region | One per region that carries sessions |
| Worker pool | Workers of one provider, region and machine profile (a *placement*) | Any provider | Many |

**Providers are adapters** behind the existing boundary (ADR-082). Adding a provider means one
adapter that supplies, and passes the conformance kit (PROV-07) for:
1. idempotent create, list, inspect and terminate, with typed outcomes (ADR-087);
2. a worker identity proof the control plane verifies at enrollment (EC2: signed instance
   identity; Nebius: an allocation-bound launch credential checked against the Nebius API);
3. a boot image recipe (one worker bootstrap, many app images, PROV-05);
4. the network route facts the gateway needs (PROV-04);
5. prices and billing granularity per profile.
Nothing above the adapter names a provider.

**Connecting clouds without a private network for the MVP.**
- Workers reach the control plane over public HTTPS, as they already do.
- A gateway reaches a worker through the worker's mutual-TLS ingress, bound to the allocation
  and replica generation. Off AWS it listens on a public address that admits only the
  gateways' egress addresses.
- WebRTC media goes through a TURN relay; a worker accepts ICE only from its relay.
- Images: each placement pulls from a registry it can reach. A revision's exact image digest is
  copied to the placement's registry at prepare time (Nebius Container Registry for Nebius),
  so a worker never needs another cloud's credentials. Weights follow the same rule.
- Secrets: the control plane delivers a revision's secrets to the enrolled worker over its
  authenticated channel, so the mechanism is the same on every provider (CORE-02e).

**Placement is explicit first.** A revision lists the providers and GPU types it allows; the
controller allocates within those. Automatic choice by price, supply and latency comes after
both providers are measured.

**MVP:** Nebius L40S workers join the AWS control plane and AWS edge. A Nebius-region edge
(gateway and relay in `eu-north1`) is the first step once latency is measured, and needs no
change to the design: gateways and relays are already separate services.

## Consequences

- One source of truth for organizations, sessions, usage and money, however many clouds.
- A session's media stays regional once each GPU region has its edge; until then Nebius
  sessions take the longer route through the AWS relay.
- The control plane is a single dependency: it must be highly available in its region, and a
  later regional failover is a separate decision.
- Cross-cloud traffic (images, weights, control calls) costs egress; copying images and
  weights once per placement keeps it to one transfer per revision.
