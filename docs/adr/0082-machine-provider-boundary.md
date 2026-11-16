# ADR-082 Machine provider boundary

Accepted 2026-11-16. The user delegated the choice after asking how Modal and Reactor
approach the provider boundary.

Providers supply machine capacity, lifecycle, inventory, and independently
inspectable resource and placement facts. SemaphoreInf owns worker enrollment,
short-lived credentials, route authorization, and the gateway and TURN contracts.
Native provider tools can help establish those facts or carry platform traffic.

Modal describes a platform-owned runtime, scheduling and networking layer across
many clouds. Reactor describes Terraform and Kubernetes across GPU providers,
with a realtime network that includes its WebRTC relay. This supports the
inference that both companies own their serving semantics above the capacity
layer. Their public sources leave the exact internal worker-enrollment protocol
private. [Modal engineering](https://modal.com/blog/modal-is-a-computer) · [Modal infrastructure](https://frontend.modal.com/blog/1-billion-annualized-run-rate-series-d) · [Reactor platform engineering](https://www.reactor.inc/careers/572316)

| Approach | Benefit | Cost |
| --- | --- | --- |
| Narrow machine contract | Common allocation ownership, identity lifecycle and route policy across providers. Future providers can qualify without AWS-specific services. | Portable bootstrap and private connectivity need implementation and operational proof. An added network hop can increase transport latency. |
| Provider-native identity and networking | Fastest path when a single provider supplies strong identity and private networking. | Each new provider must supply equivalent security, routing and failure behavior. Product behavior becomes harder to keep uniform across clouds. |

## First release

Use EC2 instance identity as evidence, SSM as the enrollment delivery channel,
and its VPC as the private route. Keep those behind the shared enrollment and route
contracts. The API continues to issue the worker's allocation and epoch credentials
after verification. Gateways and TURN use the existing private route. This delivers
the narrow boundary without putting an extra network hop into the EC2 canary.

For the second provider, qualify allocation-bound bootstrap and independent machine
inspection before issuing credentials. Evaluate a platform-managed private route if
the provider lacks a suitable path. Before using it, demonstrate route revocation,
worker and relay reachability, and added latency and jitter under the same workload
used for the direct EC2 path. Technology and live spending are separate decisions.

## Verification at the enrollment boundary

The EC2 observer checks the primary private address returned by DescribeInstances.
SemaphoreInf binds that address and its configured ingress ports to the allocation
when it redeems the challenge. The worker must confirm those values at epoch join
and replica claim. The gateway keeps its epoch-bound TLS identity check, and TURN
uses the same host with the configured ICE UDP port.

A future provider can send a short-lived launch credential to the trusted host.
SemaphoreInf records only its hash, bound to the allocation intent. Redemption
requires proof of the worker key and a unique resource found by independently
inspecting the provider's API with control-plane credentials. Redeem the launch
credential and issue the enrollment credential in the same transaction. Publish a
route after it has been independently resolved and authorized for that resource.
The live EC2 rehearsal uses its existing native proof and VPC path.
[EC2 private IPv4 documentation](https://docs.aws.amazon.com/us_en/AWSEC2/latest/UserGuide/working-with-ip-addresses.html)
