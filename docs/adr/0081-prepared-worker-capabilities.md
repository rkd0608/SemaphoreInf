# ADR-081 Prepared worker capabilities and placement

Accepted 2026-11-16 for the local PROV-02 path.

A provider that creates prepared organization workers declares the capabilities of its
selected launch profile. The controller reports the declaration at startup. The
declaration describes the configured implementation. Hosted validation proves the
deployment, security rules and device behavior in CORE-06.

| Capability | Use |
| --- | --- |
| VM isolation, private networking, verified worker identity and a pinned guest image | All four are required before recording a prepared revision intent. Instance identity may be established by the selected enrollment design. |
| UDP ingress | Required for WebRTC. EC2 declares it when the profile configures the ICE UDP port. WebSocket can use a profile without UDP. |
| Organization cache volumes | Required when enabled in the allocator. The adapter also supplies the existing cache-volume interface and its placement zone. The current EC2 implementation reports this capability as unavailable until ADR-065 lands. |
| Billing granularity | An optional declared increment and minimum in seconds. The increment must be positive and the minimum nonnegative. An omitted declaration leaves the provider's billing granularity unknown. Existing reservation accounting continues to use the declared hourly price. |

The shared placement gate evaluates the exact revision, including a staged candidate,
before quota or cache-volume reservation and before any provider create call. An
adapter can add narrower constraints. EC2 retains exact GPU shape matching and the
CPU prepared-worker limit, and uses the shared gate on its direct prepared-create
entry point. The data plane for this milestone supports WebSocket and WebRTC.

Docker and exec still use the legacy allocation interface. The provider scope decision
for enrollment and connectivity is recorded separately under PROV-03/04.

[Named profile configuration](0080-provider-profile-catalog.md) · [Local verification](../verification/local-provider-capabilities.md)
