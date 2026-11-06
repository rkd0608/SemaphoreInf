"""Static name-branching guard for the negotiation module (plan 08 sec 4 engine-bindings row).

Rule being enforced (plan 02 sec 13): "capability negotiation rules, capability flags only —
never model names or version strings". Detection is a source scan of
``semaphore_adapters/negotiation.py`` whose hits are conformance FAILURES (plan 08 sec 4 row),
not style hints:

1. Identity identifiers: ``model_id`` / ``model_name`` / ``model_revision`` / ``model_family`` /
   ``model_tag`` / ``engine_version`` / ``engine_tag`` / ``engine_image`` / ``engine_release`` /
   ``pinned_image`` — any occurrence means identity reached the decision module.
2. Known model-name literals (case-insensitive): the onboarding pipeline deliberately names
   demo profiles by CAPABILITY SHAPE, so any such literal in negotiation source is a hit. The
   list is extended deliberately as models onboard (one-line change here, not inline greps).
3. Version-branching idioms: a ``...version...`` followed by an ordering/equality operator
   (``decode("v2") >= ...`` class bugs) — version-dependent dispatch would break the
   engine-replaceability ADR-006 buys us.
4. Dynamic name probing: ``.startswith(`` / ``.endswith(`` on the negotiation module (dispatch
   by string prefix is name-branching with extra steps; flags are the only legal discriminator).

Allowed (explicitly NOT hits): capability flag identifiers, the word "version" inside docstring
prose with no operator after it, and workflow references like ``plan 08 sec 4``.
"""

import re
from dataclasses import dataclass
from pathlib import Path

__all__ = ["NEGOTIATION_MODULE", "GuardHit", "hits_are_safe", "scan"]

NEGOTIATION_MODULE = "negotiation.py"

_FORBIDDEN_IDENTIFIERS: tuple[str, ...] = (
    "model_id",
    "model_name",
    "model_revision",
    "model_family",
    "model_tag",
    "engine_version",
    "engine_tag",
    "engine_image",
    "engine_release",
    "pinned_image",
)

_FORBIDDEN_NAME_LITERALS: tuple[str, ...] = (
    # Capability-shaped demo profiles mean no model identity ever reaches negotiation; any
    # literal here is a hit. Extend deliberately as new models onboard (single place).
    "minicpm",
    "qwen",
    "higgs",
    "moshi",
    "ultravox",
    "voxtral",
    "kimi",
)

_VERSION_BRANCH_RE = re.compile(r"\w*version\w*\s*(==|!=|<=|>=|<|>)")
_NAME_PROBE_RE = re.compile(r"\.(startswith|endswith)\(")


@dataclass(frozen=True, slots=True)
class GuardHit:
    """One guard violation: line number, class, and the offending source line (verbatim)."""

    line: int
    kind: str
    text: str


def scan(source: str) -> tuple[GuardHit, ...]:
    """Scan negotiation-module source text for the forbidden patterns.

    Args:
        source: The full text of the negotiation module under test.

    Returns:
        All guard hits (empty tuple == flags-only clean). Deterministic line ordering.
    """
    hits: list[GuardHit] = []
    lowered_lines = source.splitlines()
    for number, line in enumerate(lowered_lines, start=1):
        lowered = line.lower()
        for ident in _FORBIDDEN_IDENTIFIERS:
            if ident in lowered:
                hits.append(GuardHit(number, "identity_identifier", line))
        for literal in _FORBIDDEN_NAME_LITERALS:
            if literal in lowered:
                hits.append(GuardHit(number, "model_name_literal", line))
        if _VERSION_BRANCH_RE.search(line):
            hits.append(GuardHit(number, "version_branching", line))
        if _NAME_PROBE_RE.search(line):
            hits.append(GuardHit(number, "name_probing", line))
    return tuple(hits)


def scan_module(package_dir: Path) -> tuple[GuardHit, ...]:
    """Scan the installed negotiation module file (used by pytest and the conformance G1 group).

    Args:
        package_dir: The ``semaphore_adapters`` source directory containing ``negotiation.py``.
    """
    return scan((package_dir / NEGOTIATION_MODULE).read_text(encoding="utf-8"))


def hits_are_safe(hits: tuple[GuardHit, ...]) -> bool:
    """True iff the negotiation module contains zero forbidden patterns (G1 checks this)."""
    return not hits
