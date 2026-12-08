"""Refuse an uninstrumented M0 selection before acquiring credentials or resources."""

import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from staging_suite import validate_measurement_selection


def check(plan, names=(), row="staging", executing=False, keep=False):
    validate_measurement_selection(plan, names, row=row, executing=executing, keep=keep)


@pytest.mark.parametrize(
    "row,names",
    [
        ("m0", []),
        ("m0-pilot-a", ["steady-reuse"]),
        ("m0-admission", ["p25-l2"]),
        ("m0-curve-echo", ["m0-curve-echo"]),
    ],
)
def test_m0_cannot_silently_use_a_legacy_packet(row, names):
    with pytest.raises(ValueError, match="freshly frozen"):
        check({}, names, row=row)
    check({"plan31_m0": True}, names, row=row)


def test_m0_execution_preserves_the_stack_but_offline_validation_is_free():
    check({"plan31_m0": True})
    with pytest.raises(ValueError, match="--keep"):
        check({"plan31_m0": True}, executing=True)
    check({"plan31_m0": True}, executing=True, keep=True)
    check({}, ["steady-reuse"], executing=True)


def test_l2_needs_timings_even_outside_m0():
    with pytest.raises(ValueError, match="Server-Timing"):
        check({}, ["p25-l2"])
    check({"inputs": {"benchmark": {}}}, ["p25-l2"])
    with pytest.raises(ValueError, match="boolean"):
        check({"plan31_m0": "true"})
