import pytest
from stage_http_start import check_start


@pytest.fixture
def idle():
    return {
        "spec_summary": {"protocol": "http_stream", "gpu": {"count": 0}, "min_warm": 0},
        "active_revision_id": "r",
        "desired_revision_id": "r",
        "open_sessions": 0,
        "available_slots": 0,
        "ready_replicas": 0,
        "starting_replicas": 0,
        "runtime": {
            "allocations": [],
            "replicas": [],
            "allocations_truncated": False,
            "replicas_truncated": False,
            "cleanup_pending_allocations": 0,
        },
    }


def test_cold_and_serving_are_distinct(idle):
    check_start(idle, "cold")
    with pytest.raises(ValueError):
        check_start(idle, "serving")
    idle.update(available_slots=1, ready_replicas=1)
    check_start(idle, "serving")
    with pytest.raises(ValueError):
        check_start(idle, "cold")


@pytest.mark.parametrize(
    "field",
    [
        "allocations",
        "replicas",
        "allocations_truncated",
        "replicas_truncated",
        "cleanup_pending_allocations",
    ],
)
def test_refuse_ambiguous_start(idle, field):
    idle["runtime"][field] = True
    with pytest.raises(ValueError):
        check_start(idle, "cold")


def test_no_gpu_launch_or_revision_change(idle):
    idle["spec_summary"]["gpu"]["count"] = 1
    with pytest.raises(ValueError):
        check_start(idle, "cold")
    idle["spec_summary"]["gpu"]["count"] = 0
    idle["desired_revision_id"] = "next"
    with pytest.raises(ValueError):
        check_start(idle, "cold")
