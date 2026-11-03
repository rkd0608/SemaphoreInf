"""sema-runner: engine client + adapter host.

Responsibilities (plan 02 §11, plan 06 F8/F9):
- hosts the model adapter and its engine binding (sidecar wire by default, embedded exception
  path per ADR-006)
- enforces the adapter checkpoint policy from its ModelProfile
- self-fencing on lease loss: revive -> refresh lease -> else fence-self, checkpoint, park
- emits fenced session_progress metering ticks (ADR-010)

No local trust: a revived runner must re-validate its lease before emitting anything (invariant I4).
"""

__version__ = "0.1.0"
