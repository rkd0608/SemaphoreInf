# S4.2 evidence: shared control plane and independently placed agents (2026-11-08)

- **Task:** plan 13 S4.2 (user: "Yes, start S4.2"). S3 stays open; it is not waived.
- **Design:** [ADR-060](../adr/0060-shared-control-plane-agent-api.md).
- **Spend:** CPU only, no cloud or GPU.
- **Result: PASS** on a real multi-container network topology.

## What was built

- **Agent API.** The control plane serves `/v1/agent/*`: join, renew, leave, replicas, claim,
  transition and logs.
  - Calls are authenticated by **per-agent tokens**. A token authorizes exactly one agent ID,
    and only its SHA-256 is stored (migration
    [0007](../../infra/migrations/0007_agent_tokens.sql)).
  - The token reaches the agent through its process environment, and is stripped from the
    model's.
  - Member epochs travel with every call, so ADR-057 fencing works unchanged over the network.
  - Fencing and conflict errors map back to the same sentinel errors on the agent side.
- **One agent loop for both modes.** It now runs on an `AgentDirectory` interface:
  - the database store for local agents (the S2/S3 path, unchanged);
  - `appapi.AgentClient` for remote agents (`sema-app agent --control-url`, token in
    `SEMA_AGENT_TOKEN`, **no database credential**).
- **The control plane sweeps** periodically, so agents need no sweep permission.
- **Contained fleet replicas.** A contained agent still owns exactly one model process. The
  app's `max_replicas` now bounds the fleet of such containers.
- **Operator command:** `sema-app agent-token create --name <agent>`.

## Proof: `TestS42SharedControlPlaneAcrossIndependentlyAddressedAgents`

The topology is **six containers** on one Docker network, each with its own network address:
- Postgres;
- the control-plane API with its sweeper;
- a gateway;
- two contained agents, `agent-a` and `agent-b`, each running the echo model as a local process
  in its own container.

Every component is a real process and they communicate only over the network. Agents reach
the control plane at `http://cp:8090`, and the gateway reaches replicas at
`http://agent-a:8765` and `http://agent-b:8765`. The test client reaches only the gateway's
published port. Setup used the real customer and operator CLI: create a tenant, create the
agent tokens, then deploy.

| Scenario | Result |
|---|---|
| Two concurrent sessions | Pinned to replicas on **different agents**; each billed once |
| Token scope | `agent-a`'s token cannot join as `agent-b` (403) |
| Credential isolation | Neither agent container holds a database DSN; the model process has **zero** `SEMA_*` variables |
| `docker kill` an agent mid-session | Session ended explicitly (`upstream_disconnected`, because the model died with its container; otherwise `replica_lost`) and billed once. The dead agent's replica was fenced `lost`, and a replacement container with the same ID rejoined and served |
| `docker kill` the gateway mid-session | Client closed. The restarted gateway settled it as `gateway_lost`, billed once; a new session served |
| Brief database pause | Live session kept echoing; no member fenced |
| Control-plane API stopped past the lease | Agents could not renew, so they **fenced themselves** and stopped their models; the session ended explicitly and was billed once. After the API restarted, the agents rejoined and the fleet recovered by itself |
| Delete | Every replica on both agents retired; no model listening afterwards |

Invariants were checked after each step: exactly-once usage, `held` matching open sessions, and
no open session on a lost replica.

- **Runs:** the first run failed because of a wrong expectation in the test, kept on record
  here: it assumed `replica_lost`, but the gateway sees the upstream drop first. After that fix,
  2 consecutive passes. Cleanup removed every labelled container and the network.
- **Also passing:** the full `go vet ./...` and `go test -race ./...`. golangci-lint is clean on
  the S4.2 files. One older B5 errcheck finding remains logged.

## Limits

- **Single Docker host.** Separate network namespaces and addresses, but one machine, so this is
  not real cross-host latency or loss. Do not read it as provider or cross-region proof.
- **Plain HTTP** inside the operator network. TLS at the front door or a service mesh is a
  deployment requirement (ADR-060), not proven here.
- **Provider reachability is not built.** The concrete Modal adapter, and a provider-reachable
  address for replicas (tunnel or ingress), are not built. They remain for S4.5, together with
  the S4.1 allocator's real provider.
- **The gateway still reads the database directly.** It is part of the control plane by design.
