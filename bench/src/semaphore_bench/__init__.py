"""semaphore-bench: deterministic fleet simulator, fault-inject format, chaos catalog, reports.

Sim-agent ownership (Wave 1, docs/plan/08-agent-workforce.md §2): this package only.

- ``sim.fleet`` — ``GpuHost`` / ``FleetSnapshot`` / ``SessionReq`` value types and a
  controllable ``SimClock`` (never wall-clock).
- ``sim.inject`` — scriptable fault-inject dataclasses plus the ``FaultScript`` timeline.
- ``scenarios.catalog`` — the declarative CH-01..CH-30 registry (plan 05 §3), no executor.

Constitution: every scenario report asserts invariants I1-I6 (plan 05 §1) and the
benchmark thresholds of plan 05 §7; the deterministic-simulation row of plan 05 §2 is the
branch that owns this package's engine work.
"""

__version__ = "0.1.0"
