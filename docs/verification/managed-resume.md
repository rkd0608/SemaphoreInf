# Managed resident resume - local proof

Verified 2026-11-04. Real Postgres + actual Python runner process + FakeEngine + authenticated WebSocket.
No GPU allocation, new model qualification, deployment or external upload. [ADR-020](../adr/0020-managed-resident-resume.md).

## What changed

Managed resume no longer invokes standalone TryBump. It locks the capacity authority and session,
checks tenant/live exact owner/epoch/reservation, and atomically commits the next epoch, updated
activation receipt, RECOVERING status and audit record. Fleet snapshot, budget, slots and revision
remain unchanged. Only rebind ACK followed by readiness confirmation permits ACTIVE.

The agent probes/adopts existing ACTIVE execution before advancing authority; RECOVERING retry uses
its existing committed epoch. Rebind cannot spawn a process or change its runner/model. Runtime identity
is updated only after ACK. An older known resident handle can be stopped under a newer confirmed
ownership generation if recovery is abandoned; a stale generation cannot stop newer execution.

The gateway invokes the managed handoff after credential and replay-cursor checks. Handoff failure
clears attachment and emits no session.resumed/replay. Its uncertain outcome is reported with an explicit
state-loss/unverified-state event; retrying the pending handoff or closing is supported. Successful replay
preserves sequence/clock, stamps the confirmed epoch and substitutes cancellation for unheard audio.
Old client input and old-epoch output are fenced.

Authenticated realtime upgrades are allowed for ACTIVE or RECOVERING. A recovering connection, or a
reconnect after prior streamed events, cannot send ordinary input until an authorized resume establishes
the replay cursor and attachment. New connections do not silently bypass the handoff.

## Tests and evidence

- Twelve concurrent direct resume transactions against one expected epoch: exactly one winner; all
  others receive stale-epoch errors. Capacity snapshot before/after is identical.
- Wrong tenant/owner, unknown session, expired/not-ready/closing session, invalid epoch/time, missing
  reservation, incompatible receipt, cancelled operation and missing fleet fail closed.
- A forced final audit failure rolls back the epoch, activation receipt and status together.
- Failed rebind leaves RECOVERING with capacity held; retry completes that epoch without a second bump
  or process start. Agent tests reject missing authority/runtime, absent model, old expected epoch,
  transaction failure and close racing readiness.
- Gateway tests reject bad credentials/cursors before handoff, suppress replay and detach on pre/post-
  commit failure, validate returned authority, preserve replay sequence/clock, cancel unheard audio,
  reject displaced clients and discard old-epoch output.
- The real Postgres/Python/WebSocket integration injects a failed rebind, observes epoch 2/RECOVERING
  and unchanged capacity, reconnects and completes the same epoch, adopts/renews the existing child,
  continues streaming, rejects an epoch-1 release and stops/reaps/releases on close.
- Built --dev-python executable smoke passed actual disconnect/reconnect: epoch 1 -> 2, cancellation
  instead of unheard replay audio, fresh epoch-2 output and clean close. Test credentials were ephemeral
  process environment values and were not written to files or logs.

Full Go race suite, lint and per-package coverage gates pass. Recorded coverage: directory 85.7%, agent
85.8%, gateway 78.8%, sessions 84.0%, runnerlink 88.5%, admission 100%, placement 97.6%. Tests use a
fresh disposable DB; the separate executable smoke database retains only local test history. Service,
child processes and database were stopped after verification. No remote CI result is claimed.

## Local use

Follow [managed Python setup](managed-python-streaming.md). Create a supported fake session and connect
with the tenant bearer Authorization header. On reconnect, send this before ordinary input:

```json
{"type":"session.resume","resume_token":"LOCAL_TENANT_CREDENTIAL","last_acked_seq":0}
```

Use the last processed event sequence in a real client; zero intentionally demonstrates cancellation
of all unheard audio in the smoke test. The local envelope credential is the same operator-provided
credential used for the upgrade. It is not a production short-lived session credential design.

Wait for session.resumed before submitting new input. Replay retains event identities for client
deduplication. An invalid/reclaimed cursor reports explicit state loss rather than skipping a gap.
Close via the lifecycle API when abandoning recovery; do not release capacity from a socket disconnect.

## Limits

This proves **resident local FakeEngine resume**, not model/process/host crash recovery, GPU state
export/import, acoustic heard alignment or private engine KV reconstruction. The real MiniCPM-o GPU
probe evidence and its full-hour/pause/checkpoint/profile gaps are unchanged.

Replay lives in the current gateway process. Cross-gateway/crash replay persistence, durable per-resume
request IDs, remote authenticated agent RPC, provider execution discovery, production credentials/quotas,
WebRTC and billing remain open. A committed resume can be recovered by reading RECOVERING, but no
exactly-once request replay guarantee is claimed across separate gateways/controllers.

Pending handoff is not automatically marked ready by generic reconciliation; it can be retried through
resume while its lease remains live. Close or expiry requires confirmed stop before capacity return.
