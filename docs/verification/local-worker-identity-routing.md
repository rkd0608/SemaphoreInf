# Local worker identity routing

2026-11-16. This is the first PROV-03 slice under the
[machine provider boundary](../adr/0082-machine-provider-boundary.md).
The worker's challenge and credential wire format stays compatible. The API
chooses the verifier from the server-side launch profile and rechecks that profile
before issuing a credential. The EC2 verifier checks the exact configured launch
profile before asking STS and the independent EC2 observer for evidence.

| Check | Observed result |
| --- | --- |
| Trusted verifier selection | A proof with a different provider name could not change verifier selection. Unregistered and malformed profile IDs were refused. |
| Durable binding | PostgreSQL read the launch profile from the allocated instance, kept it out of the wire challenge, and refused a mismatched profile without consuming the valid challenge. |
| Provider evidence | Simulated STS and EC2 accepted the pinned profile. A different recorded profile was refused before any provider request. The existing challenge, network and metadata checks passed. |
| Channel and worker compatibility | The resource-bound relay accepted the matching challenge and rejected the wrong resource. The compiled CPU worker still enrolled, verified its MinIO bundle, and reached ready after a new epoch. |

The focused race suite and vet passed against PostgreSQL, MinIO and Docker.
Wrapper cleanup was confirmed. EC2 and SSM responses were simulated. Portable
bootstrap for providers without native identity and any additional private route
remain separate work.
