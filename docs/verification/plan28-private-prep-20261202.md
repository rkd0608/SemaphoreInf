# Private worker preparation, 2026-12-02 ET

Local implementation and tests only. No cloud apply, worker bake, IAM mutation or paid run.

The Nebius profile can request no public address and use ADR-120 outbound links. Enrollment
checks both the provider's public-address request and observed status, requires a private
address and returns a private route. Private mode rejects direct ICE ingress. Public profiles
retain their existing behavior and have distinct placement identities.

The staging proposal adds a TCP Network Load Balancer with two static public addresses and
one listener per gateway. TCP preserves the existing allocation/epoch mutual TLS exchange;
target groups disable client address preservation and gateways admit the NLB security group.
The API distributes the applied listener addresses and gateways bind port 18444. Link mode
omits the legacy gateway egress rule for arbitrary public worker addresses. This is a proposal;
no endpoint exists from this work. AWS documents the NLB DNS format and TCP routing in
[Network Load Balancers](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/network-load-balancers.html)
and [target group attributes](https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html).

Private worker groups create no ingress rule. Their frozen policy names service purposes,
ports and individual destinations; references to the new run's gateway addresses and declared
control, registry and object-store endpoints resolve once before group creation. The runner
saves the resolved policy. Public service destinations must be globally routable /32s; private,
loopback and metadata addresses are rejected for those purposes. Missing dependencies and
unresolved references refuse before group creation. DNS drift does not broaden an existing
policy. DNS and metadata are host dependencies, separately declared. Nebius documents its
network resolver at 169.254.169.2 in [DNS overview](https://docs.nebius.com/vpc/dns/overview)
and its metadata hostname in [VM metadata](https://docs.nebius.com/compute/virtual-machines/instance-metadata).
The exact metadata IP and final dependency addresses still require the frozen provider inventory.
Test literals are synthetic fixtures, not a live destination proposal.

Workload containers retain their separate internal networks and now explicitly pin upstream
DNS to their own loopback namespace, verified from Docker inspection. This closes reliance on
Docker's host resolver forwarding behavior, described in [Docker networking](https://docs.docker.com/engine/network/#dns-services).

Verification:

- Registered run `/private/tmp/p28-all-case-prep-20261201/private-a`: race-enabled private
  profile/enrollment tests and a real Docker workload passed. A WebSocket response traversed
  the forwarder while DNS, metadata and external connection probes failed. All 62 selected
  Go sources matched. Owned container/network absence and job settlement were verified.
- Provider package regression passed separately, including legacy public behavior.
- 77 selected staging Python tests passed; one optional compiled-CLI test skipped. This
  exercises simulated provider policy operations and the real embedded bootstrap Python.
- `terraform fmt -check` and offline `terraform validate` passed using AWS provider 6.17.0.
  The first sandboxed validation could not start the provider process; the authorized local
  validation outside that restriction succeeded. No Terraform plan or apply ran.

Remaining: fresh scoped live inventory, narrow worker IAM grant/change proposal, final egress
addresses, hosted security probes, private versus WebRTC placement, complete CPU/GPU campaign
schedule, source/artifact freeze, fresh bake and exact-diff review. Hosted behavior and real
GPU/security qualification remain unverified. The full campaign is not ready for paid approval.
