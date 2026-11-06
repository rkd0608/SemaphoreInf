# ADR-020 - Capacity-preserving managed resident resume

Status: Implemented and locally verified, 2026-11-04. Local FakeEngine qualification only.

Directory resume locks fleet then session, checks tenant, exact current live owner/epoch and reservation,
and commits epoch+receipt+RECOVERING+audit in one transaction. Capacity and fleet revision do not change.
Standalone legacy TryBump remains prohibited. Rebind is an agent act serialized with start/stop; it may
only attach a newer confirmed epoch to the same existing process/model/runner. No spawn is allowed.
Only the acknowledged handoff returns ACTIVE. Pending RECOVERING is retryable through the same resume
flow; generic reconciliation does not claim it ready, but expiry or close can stop the older known process
before releasing the current reservation. A failed DB commit is an uncertain outcome, resolved by reading
intent, never rolling the epoch back.

Gateway accepts an injected managed handoff callback. Resume authority comes from the authenticated
HTTP connection; a separate envelope credential is checked against the tenant's local credential as
well. Hooks are configured only for the co-hosted local Python composition. Legacy resume behavior
remains unchanged. Handoff error detaches delivery and reports explicit state loss; it cannot report
session.resumed or replay output. Sequence/cursor checks precede handoff. On success, replay retains
sequence/clock and converts unacknowledged audio to cancellation, after runner rebind cancels unheard work.

This preserves resident session identity through client reconnect; it does not establish crash recovery,
model KV checkpointing, acoustic alignment or private-context qualification on a GPU. Cross-gateway replay
persistence, durable resume request IDs and remote agent RPC are outside this local milestone.
