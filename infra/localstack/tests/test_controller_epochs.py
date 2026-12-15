import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import workloads


def test_controller_restart_declares_its_fault_capability():
    assert workloads.controller_restart.needs == frozenset({workloads.caps.RESTART_CONTROLLER})


def test_fleet_epochs_preserve_placement_identity_and_require_each_rejoin():
    def row(clusters, epochs):
        return json.dumps(
            {"msg": "fleet controller joined", "clusters": clusters, "epochs": epochs}
        )

    first = row(["cpu", "gpu"], [1, 5])
    assert workloads.controller_has_new_epoch(
        workloads.controller_join_epochs([first, row(["gpu", "cpu"], [6, 2])])
    )
    assert not workloads.controller_has_new_epoch(
        workloads.controller_join_epochs([first, row(["cpu", "gpu"], [1, 6])])
    )
    assert not workloads.controller_has_new_epoch(
        workloads.controller_join_epochs([first, row(["cpu"], [2])])
    )
    assert not workloads.controller_has_new_epoch(workloads.controller_join_epochs([first, first]))


def test_controller_epoch_reader_ignores_incomplete_or_invalid_evidence():
    invalid = [
        '{"epoch": 2',
        "null",
        "[]",
        json.dumps({"clusters": ["cpu"], "epochs": [True]}),
        json.dumps({"clusters": [["cpu"]], "epochs": [2]}),
        json.dumps({"clusters": ["cpu", "cpu"], "epochs": [2, 3]}),
    ]
    assert workloads.controller_join_epochs(invalid) == []
    assert workloads.controller_has_new_epoch(
        workloads.controller_join_epochs(
            ["INFO controller joined epoch=1", '{"msg":"controller joined","epoch":2}']
        )
    )
