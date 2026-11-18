# ADR-091 — Workers enroll themselves with a provider proof

Accepted, 2026-11-18 (user decision). Related: [ADR-082](0082-machine-provider-boundary.md),
[ADR-088](0088-nebius-second-provider.md), [Plan 20](../plan/20-local-end-to-end.md).

## Context

A new worker must prove it is the machine the controller launched for its allocation before it
receives artifacts, secrets or sessions. Enrollment had two calls:

1. `POST /v1/worker-enrollment/{allocation}/challenge` creates a one-use challenge for the
   worker's public key. It required the **admin token**.
2. `POST .../redeem` is called by the worker itself, over the private API. It sends a key
   signature and a provider proof bound to the challenge. On EC2 the proof is a presigned STS
   `GetCallerIdentity` (60 s) with the instance role. The verifier requires the principal to
   be `assumed-role/aws:ec2-instance/<the allocation's recorded instance>`, then describes the
   instance for its private route.

Because of step 1, an operator had to request the challenge for the worker and pass it in.
On EC2 that operator was `worker-relay`, carrying both messages over Systems Manager Run
Command. Nothing ran it automatically:
- the W0 runner ran it by hand for its one worker;
- the controller never did.

So a scale-up or replacement on EC2 waited unenrolled until the provision grace released it.
This explains the 2026-11-17 relaunch loop (36 workers, each killed about 60 s after launch).
The local provider worked only because it relayed its own workers.

Relaying from the controller would need Systems Manager `SendCommand` on every worker. That
is root on each machine, so the controller would become a far larger target.

Systems that run agents across machines and clouds use the opposite model: the machine dials
out and proves itself. Examples are Kubernetes TLS bootstrapping, SPIFFE/SPIRE node
attestation, and HashiCorp Vault's AWS IAM authentication.

## Decision

**A worker requests its own challenge, authenticated by a provider proof.**

- New route: `POST /v1/worker-enrollment/{allocation}/claim`, body
  `{public_key, provider_ref, provider_proof}`. No operator credential.
- The server accepts the claim only when all of these hold:
  - the allocation is running, not an orphan, with no release requested;
  - its revision and artifact match its ledger row;
  - `provider_ref` equals the allocation's recorded provider reference;
  - the allocation's identity verifier accepts the proof for a **claim binding**.
- A claim binding is the challenge binding with an empty nonce: allocation, provider
  reference, public key. Every issued challenge has a `wn_` nonce, so a claim proof can never
  redeem, and a redeem proof can never claim. On EC2 it is the same presigned STS request,
  valid for 60 s.
- An accepted claim returns the ordinary one-use challenge, which the worker redeems as before
  with a second, nonce-bound proof. `RedeemWorkerChallenge` is unchanged. The first claim for
  an allocation holds it until its challenge expires (2 minutes) or is redeemed, as an
  operator-issued challenge did.
- Claims are rate limited per server. Forged proofs are rejected on format and freshness before
  any outbound call.
- The worker retries refused claims with backoff until its enrollment deadline. At boot it can
  arrive before its allocation's provider reference is recorded.

**Each provider supplies one attestor, behind the existing `WorkerIdentityVerifier`:**
- EC2: the instance-role STS proof.
- Local stack: the local test identity, valid only on a loopback API.
- A provider without signed machine identity: a one-use join token the controller puts in the
  machine's start-up data, stored hashed and bound to one allocation (built with the next
  provider).

**Every provider launches self-enrolling workers.**
- EC2 user data runs `prepared-worker --enroll-self`.
- The local provider starts its workers the same way and stops relaying.
- The operator `challenge` route and `--enroll-stdio` remain for a manual recovery.
- The staging harness no longer relays.

## Consequences

- Scale-ups and replacements enroll with nobody watching, on every provider.
- No component holds Systems Manager command rights over workers.
- A new provider needs create, list, inspect, terminate and one attestor.
- Workers need outbound HTTPS to the private API, as they already did to redeem.
- Each enrollment makes two STS calls on EC2 instead of one.
- Enrollment failures surface as the existing `never_ready` failed starts.
- An attacker inside the VPC could claim an allocation only with that exact instance's role
  credentials. Those credentials are reachable only from that instance's metadata service,
  with IMDSv2 and a hop limit of 1.
