# ADR-021 - Authenticated agent lifecycle RPC

Status: Implemented and locally verified, 2026-11-04. Local separate-process qualification only.

Define generated protobuf/gRPC lifecycle and lease-confirmation services. The control plane retains the
Postgres authority and lifecycle transaction/controller. Its runtime seam calls a separate sema-agent.
The agent owns its Python children and re-confirms every requested operation with the control plane;
client-supplied ownership, expiry or model configuration is never sufficient authority.

Mutual TLS verifies chains and an exact configured URI identity for each role. The control-plane
confirmation service scopes reads to the authenticated agent identity. The agent only accepts its
configured control-plane identity. No insecure fallback or shared tenant bearer credential is used for
internal RPC. Unary operations have bounded deadlines and message sizes; errors expose stable codes,
not database, filesystem or certificate contents. No credential files are generated into the repository.

Operations are ready, adopt, publish-lease, resident rebind and stop. Lease confirmation compares session,
runner, model, epoch and agent against directory state and checks operation-appropriate lifecycle status.
Expired generations may be stopped, never started/adopted/rebound. A failed or ambiguous RPC cannot
mark ACTIVE or return capacity. Retried ready uses the agent's exact-generation process registry; restart
with an unknown old execution remains fail-closed and needs operator reconciliation.

This slice transports lifecycle only. Media continues on the existing explicitly local composition;
remote agent mode exposes lifecycle without pretending that gateway media has crossed the RPC wall.
A bounded streaming Envelope transport, durable execution discovery, certificate rotation/issuance,
fleet registration, real GPU qualification and production deployment remain separate work.

The temporary lifecycle-only restriction and transport limits are extended by
[ADR-022](0022-bounded-agent-media-rpc.md): remote media is now locally qualified; production
stream recovery and fleet qualification remain open.
