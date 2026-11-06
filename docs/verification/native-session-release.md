# Native session release verification

2026-11-04. CPU/local protocol fixtures and real Postgres only. No cloud or GPU allocation.
[ADR-025](../adr/0025-native-session-release-ack.md).

Superseded release criterion: a matching session.closed can also follow failed cleanup in the pinned
engine. The later [engine-release correction](engine-release-extension.md) requires an explicit successful
resource signal, unavailable in the current image. The historical fixture checks below establish the
transport path, not sufficient proof of native reclamation.

Implemented actual documented session.close/session.closed in the sidecar and supervised runner.
The parent checks native/platform/model identity and stop generation, then kills/reaps the runner.
The agent caches a positive receipt in its tombstone so retries can finish close idempotently.

Local tests establish:

- Correct session.closed after in-flight output permits a healthy real-runner stop.
- Wrong-session ACK, native error, disconnect/EOF, timeout and event flood fail explicitly.
- A real Python worker kill cannot synthesize native removal or cold-restart model state.
- Real Postgres plus the actual real runner/sidecar transport: confirmed release closes the logical
  session and returns its reservation; a disconnected peer before ACK leaves DRAINING and holds capacity.
  Admission data in this test is explicitly synthetic and authorizes no GPU placement.
- History and continuous-soak probes fail overall when native close is unconfirmed, even when the
  history/soak portion otherwise passes. Stored historical GPU results have not been rewritten.

The native peer in local tests is a wire fixture, not a model and not hardware release proof. GPU
qualification must repeat close, demonstrate native slot reuse/rejection of the old resume identity,
and inspect real engine resource accounting. Whole-device memory dropping to zero is not the criterion
for a shared engine retaining a fixed allocation. Unknown outcomes/crashed children still require
provider/engine reconciliation before capacity can be released.

The [GPU preflight](gpu-wave2-readiness.json) now labels this gap native release **GPU verification**;
its full-seal gate stays blocked on real state hooks and the other unqualified requirements.
No budget was reserved or increased. No extra progress recorder or credentials were added.

Validation: complete local Go race suite and coverage floors pass; final package coverage is agent
86.4%, runnerlink 81.2%, directory 86.0%, checkpoint 93.3%, agentrpc 85.3%, gateway 79.0%, sessions
84.0%, placement 97.6% and admission 100%. Python regressions: 47 adapter/bench tests and 40 validation
tests pass. Go/Python lint/format pass. No remote CI or GPU test result is claimed.
After verification, the disposable database was removed and the owned Postgres instance was stopped;
protocol fixtures and child runners were reaped by their tests.

Primary reference: [pinned-version event catalogue](https://docs.vllm.ai/projects/vllm-omni/en/v0.32.0/serving/realtime_duplex_api/#server-to-client),
cross-checked against the cached exact-commit reference described in ADR-025.
