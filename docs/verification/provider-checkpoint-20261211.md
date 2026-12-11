# Provider engineering checkpoint, 2026-12-11

Committed at the user's explicit request as work in progress. Includes shared provider
registration, expiring readiness/diagnostics, exact-profile enrollment, EC2/Nebius observers,
Scaleway/DigitalOcean adapters, image-preparation source and unapplied IAM wiring.

Earlier focused local fake/race/PostgreSQL checks passed. The broader current race run
`sema-supply-pg-9_urlijz` reported a failure in
`TestPgNameReuseWaitsForTheDeleteToComplete`: `stale cleanup invoked the remover`.
The full suite is not green; its cause remains unresolved. Final vet/build/spec verification
from that wrapper is not claimed. Shell syntax and diff whitespace checks passed.

DigitalOcean multi-page size discovery currently fails closed; shape/GPU eligibility review
and real neocloud qualification remain open. No paid GPU, hosted deployment, live IAM/DNS
change or resource teardown was performed. SDK0.1.1 is separately published and verified.
