"""Declarative chaos-scenario specs for CH-01..CH-30.

``catalog`` is a typed registry of scenario rows (id, name, asserted invariants) transcribed
from plan 05 §3. It is spec-only on purpose: the executor that builds a FaultScript and
folds it through the fleet sim is Wave-4 integration work (plan 08 §2), not Wave 1.
"""
