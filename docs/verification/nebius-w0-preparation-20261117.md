# Starting Nebius W0 qualification

2026-11-17. The user requested W0 end-to-end testing in the context of the
signed-in Nebius project, then asked to build Nebius alongside AWS.

## Nebius private worker plan

The authenticated Terraform plan produced exactly two additions: one private
`cpu-d3/2vcpu-8gb` VM and one 20 GiB disk from an exact Ubuntu 24.04
driverless boot image. The project and subnet match the earlier preflight.
The plan uses Nebius provider 0.6.69 and a run label on both resources.
The mock topology test passed. No plan was applied. Raw plan and log are
kept in the private per-attempt output directory.

## Local W0 fixture rehearsal

The run used a disposable PostgreSQL 16 Docker container, the compiled
`sema-app` client, a Docker media fixture, Chrome, and the platform TURN
relay. This is local product evidence.

| Check | Observed result |
| --- | --- |
| Local OIDC organization sign-in | Passed in 0.53 s |
| Resident WebSocket and usage settlement | Passed in 11.18 s |
| Isolated WebRTC through TURN/UDP | Passed in 17.06 s, decoded red then blue after a control |
| Isolated WebRTC through TURN/TLS | Passed in 16.38 s, decoded red then blue after a control |
| Direct UDP browser case | Failed at 180.70 s. Chrome did not return a report, so the run cannot determine whether the problem was browser launch or transport. The host also reported process exhaustion during this case. |

The wrapper verified removal of the disposable database container and
cleared its local job registration. The raw Go test events are retained
locally. Hosted provision, enrollment, public HTTPS and browser sign-in,
both fixtures, usage reconciliation, and provider teardown remain open.
