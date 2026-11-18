"""The target boundary: workloads run only what a target allows (Plan 20 phase 5)."""

import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import target
import workloads


class ReadOnlyTarget:
    """A shared environment such as production: load and reads only, no faults."""

    name = "shared"
    faults = frozenset()
    max_workers = 3
    boot_allowance_s = 0
    assets = Path(".")
    run_id = "test"
    origin = "https://example.test"
    ca_bundle = None

    def __init__(self, directory):
        self.dir = directory
        self.calls = []

    def __getattr__(self, attribute):
        # Any other call would be the workload touching the environment.
        def record(*args, **kwargs):
            self.calls.append(attribute)
            raise AssertionError(f"workload called {attribute} on a target that allows nothing")

        return record

    def sampler(self):
        return None

    def reset_database_statistics(self):
        pass


def test_require_names_each_missing_capability():
    shared = ReadOnlyTarget(Path("."))
    with pytest.raises(target.Unsupported, match="kill-worker, restart-gateway"):
        target.require(shared, target.RESTART_GATEWAY, target.KILL_WORKER)
    with pytest.raises(ValueError):
        target.require(shared, "drop-the-database")
    target.require(shared)  # nothing asked, nothing missing


def test_fault_workloads_are_skipped_before_touching_a_shared_target(tmp_path):
    shared = ReadOnlyTarget(tmp_path)
    outcome = {}
    faults = [*workloads.FAULTS, *workloads.MORE_FAULTS]
    workloads.run_suite(shared, faults, outcome)
    statuses = {name: w["status"] for name, w in outcome["workloads"].items()}
    assert statuses == dict.fromkeys(faults, "skipped"), statuses
    assert shared.calls == []
    assert outcome["status"] == "complete"
    assert "does not allow" in outcome["workloads"]["worker-kill"]["reason"]


def test_local_stack_allows_every_fault():
    import stack

    assert stack.Stack.faults == target.FAULTS
