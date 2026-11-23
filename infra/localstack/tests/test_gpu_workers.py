"""GPU checks require observations and keep simulated evidence explicitly labelled."""

import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))


class _StarvedPlacementStack:
    """A stack whose required placement never offers a slot (R7 s5-20261123-1556-a3bc).

    The controller log holds the slot-bound warning the scaler emits since 2026-11-23;
    the app status never reaches one slot.
    """

    def __init__(
        self,
        log_lines=(
            'level=WARN msg="revision or app slot bound fully held; '
            'demand waiting for a live worker" cluster=fleet-nebius app=gpuecho '
            "revision=rev_875d679c",
        ),
        fail=False,
    ):
        self.lines, self.fail = list(log_lines), fail
        self.boot_allowance_s = 0

    def status(self):
        return {"available_slots": 0, "runtime": {}}

    def api(self, *args):
        return {"available_slots": 0, "runtime": {}}

    def log_matches(self, component, text):
        if self.fail:
            raise TimeoutError("ssm")
        return [line for line in self.lines if text in line]

    def allocations(self):
        return []


def _starved_run(stack):
    from workloads import Run

    run = Run.__new__(Run)
    run.stack = stack
    run.suite = SimpleNamespace(org="org_gpuecho")
    run.app = "gpuecho"
    run._org = "org_gpuecho"
    return run


def test_a_starved_gpu_echo_run_names_the_controllers_slot_bound_reason():
    """The starved warm start self-diagnoses: the timeout carries the controller's warn."""

    run = _starved_run(_StarvedPlacementStack())
    pattern = r"gpuecho did not reach 1 slots.*slot bound fully held.*app=gpuecho"
    with pytest.raises(TimeoutError, match=pattern):
        run.wait_slots(1, timeout=0)


def test_starved_failure_snapshot_includes_the_slot_bound_journal():
    """failure_evidence keeps the warn lines, instead of R7's three empty arrays."""
    run = _starved_run(_StarvedPlacementStack())
    journal = run.failure_snapshot()["controller_journal"]
    assert "slot bound fully held" in journal
    assert "app=gpuecho" in journal["slot bound fully held"][0]


def test_a_starved_run_without_a_readable_journal_keeps_the_plain_timeout():
    """A log read failure must not change the workload's own error."""
    run = _starved_run(_StarvedPlacementStack(fail=True))
    with pytest.raises(TimeoutError, match="gpuecho did not reach 1 slots in 0s$"):
        run.wait_slots(1, timeout=0)
