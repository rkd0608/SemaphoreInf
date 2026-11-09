# ADR-060: A shared control plane that agents reach over an authenticated API

- **Status:** Accepted 2026-11-08 (plan 13 S4.2, approved by the user: "Yes, start S4.2").
- **Builds on:** ADR-057 (fenced directory), ADR-058 (registry) and ADR-059 (allocator).

## Problem

Today every agent opens Postgres directly with a DSN. A fleet's GPU replicas run on provider
machines, so that would mean:

- shipping a raw database credential into every GPU container;
- exposing the authority database to the internet.

S4.2 also forbids proving the shared authority with a per-container copy of the database. For
the Moshi proof the database sat inside the GPU sandbox; that is not fleet authority.

## Decision

1. **Topology.** The database, the API and the gateways form the control plane and run outside
   GPU replicas. Agents run next to their replicas, which on a provider means inside the
   allocated container (contained mode). Agents never hold a database credential.

2. **Agent API.** The API process serves `/v1/agent/*`, a narrow RPC covering exactly what an
   agent's loop needs: join, renew, leave, list its replicas, claim, transition and logs.
   - Each call carries the agent's member epoch, so ADR-057 fencing applies unchanged over the
     network.
   - The server builds the replica row (endpoint, capacity, restart policy) from the registry
     spec, using the host and port the agent reports.

3. **Agent tokens.**
   - The operator issues a token per agent ID with the admin token. The database stores only
     the token's SHA-256.
   - A token authorizes exactly one agent ID. It cannot read sessions, keys or other agents'
     replicas.
   - The token reaches the agent through its process environment. Every `SEMA_*` variable is
     still stripped from the model's environment.

4. **Sweeping moves to the control plane.** The API process sweeps periodically. Agents no
   longer need sweep permission.

5. **Addressing.** Each agent advertises a host its gateways can reach. Gateways reach replica
   endpoints directly. Clients reach only gateways.

6. **Transport security.** Calls are authenticated with bearer tokens over HTTP inside the
   operator network. TLS is terminated by the deployment's front door or service mesh. Without
   TLS, a token can be read on an untrusted network. This is a stated deployment requirement,
   not something S4.2 proves.

## Scope

- **Proved on CPU:** two agents in separate containers with their own network addresses, plus
  a control plane in its own containers, all talking only over a Docker network.
- **Not proved:** a provider tunnel or ingress (S4.5) and real cross-region latency.
