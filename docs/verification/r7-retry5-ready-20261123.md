# R7 retry5 operator packet

2026-11-23. Prepared at the user’s request; no cloud calls or paid stages executed.

Fresh release: `dist/r7-assets-20261123-retry5`. Fresh bake packet and launcher:
`dist/r7-session-20261123-retry5/image-plan.json` and `launch-full-r7.sh`.
The new agent hash is `14571f6e1b7db23bf2f3fe34e20d38e67db3357c1d01cb17439f460dd2b31732`.
The prior image receipt cannot qualify a different agent. One new $5 L40S bake
precedes one $20 R7 suite; each is single attempt. The final suite freeze occurs
after the bake produces its matching real-device receipt.

Offline launcher validation and exact-topology simulated freeze/validation pass.
Required AWS Standard capacity is 21 vCPUs; no AWS CPU builder is provisioned.
The simulated receipt is used only in the isolated check, never in a runnable plan.
No live capacity, current operator IP, credentials or IAM correction was verified.
The known controller Create denial remains unresolved and may stop this run.
No allowance, reservation or paid claim was changed by preparation.

The first model copy hit disk exhaustion; its incomplete output was removed.
The final pack uses hard links to unchanged model bytes, checks all hashes and
rebuilds executables. Treat both release directories as immutable.

Run from the repository root:

```sh
bash dist/r7-session-20261123-retry5/launch-full-r7.sh --run --approve-costs
```

This operator invocation supplies cost consent. Authentication and real discovery
run in the operator process. Current IPv4 must match the pinned /32; otherwise
the launcher refuses before creating paid resources.
