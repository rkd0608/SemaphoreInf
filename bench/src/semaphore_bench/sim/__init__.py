"""Deterministic simulation side of the bench: fleet value types and the fault-inject format.

``fleet`` holds the pure value dimensions (hosts, snapshots, session requests, the sim
clock); ``inject`` holds the scriptable fault vocabulary. Neither module does I/O and
neither reads wall-clock time — the deterministic-simulation row of plan 05 §2 requires
that the same script always replays to the same trace.
"""

from semaphore_bench.sim import fleet, inject

__all__ = ["fleet", "inject"]
