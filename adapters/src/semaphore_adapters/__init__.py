"""semaphore-adapters: model adapters + conformance suite.

Adapter contract (ADR-003): each ModelProfile declares engine capabilities (negotiated, never
model-name-branching), binding mode (sidecar|embedded, ADR-006), persistence knobs (checkpoint/
restore costs, safe boundaries, state schema version, recompute cost), policy (pause_capable,
memory_policies), and economics (m_fixed, m_session profile).

Onboarding rule (plan 05 §4): a model is 'onboarded' only when its adapter passes the full
conformance suite on GPU CI. Suite: protocol correctness, checkpoint/restore roundtrip,
fencing-under-crash, corrupt snapshot, schema mismatch, pause, memory ladder, restore-vs-cold.
"""

__version__ = "0.1.0"
