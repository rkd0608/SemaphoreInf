# Agent workforce rules (operational)

Canonical doc: docs/plan/08-agent-workforce.md. Operating summary:

1. Waves, not swarm: 2–4 concurrent agents max; Wave-1 Core agent works ALONE on the correctness core.
2. Single-writer per package; cross-needs go to TASKS.md (hosted backlog), never edited directly.
3. Protobuf + package interfaces are the wall; contract changes require ADR + coordinator approval.
4. Integration gate between waves: coordinator runs cross-boundary tests + a chaos slice; agents never review each other.
5. Coordinator line-reviews the precision packages: directory, metering, admission.
6. Every spawn-brief = Read-first list + package scope + DoD (CI-verifiable) + forbidden paths.
7. Tech-hygiene rulebook is embedded in .golangci.yml + ruff.toml + buf.yaml — deprecated APIs fail CI.
