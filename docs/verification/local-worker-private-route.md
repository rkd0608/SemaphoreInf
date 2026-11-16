# Local EC2 private worker route

2026-11-16. This verifies the EC2 route contract for PROV-04 under
[ADR-082](../adr/0082-machine-provider-boundary.md).

- The EC2 identity observer returns the primary private IPv4 address of the exact
  instance that passed inspection. The operator configures the gateway TCP port
  and, for WebRTC, the TURN-to-worker UDP port. The API and controller read
  `SEMA_EC2_INGRESS_PORT` and the optional `SEMA_EC2_ICE_UDP_PORT`.
- Migration `0051_worker_private_route.sql` stores the route in the enrollment
  row in the same update that consumes the challenge. The worker's first join
  and replica claim must match that route. A named profile with an older
  enrollment lacking route evidence must re-enroll before a new join or claim.
  Existing profileless local fixtures retain their route behavior.
- The gateway TCP target and TURN UDP target use that same verified address.
  The existing gateway-path probe and epoch-bound mutual TLS still gate
  admission. AWS supplies address evidence through
  [DescribeInstances](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_DescribeInstances.html).

Focused Go race tests and vet passed. PostgreSQL covered refused join and slot
claims with another host or an unconfigured TCP port. A route test refused a
conflicting WebRTC UDP port. The compiled CPU worker and fleet ran on Docker
with PostgreSQL and MinIO. The EC2 and SSM responses were simulated. The first
integration run exposed a missing stop receipt in the new simulated fixture.
The fixture now confirms its stop before suspension, and the exact rerun passed
with cleanup verified. The live test still needs AWS VPC reachability,
private TCP from the gateway, UDP from the TURN security group, and a browser
session through the public relay. W0 provides that evidence.
