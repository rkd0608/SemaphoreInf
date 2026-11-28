"""Plan-23 Phase 1 bench freeze: campaign validation (offline)."""

import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from bench_observation import MAX_WALL_CLOCK_S, MINIMUM_SAMPLES, validate_lane


def valid_plan(campaign="bench-20261126"):
    return {
        "bench": {
            "campaign": campaign,
            "lane": "phase1",
            "workloads": ["bench-echo", "bench-recycle"],
            "minimum_samples": MINIMUM_SAMPLES,
        },
        "maximum_attempts": 1,
        "no_retries": True,
        "max_wall_clock_s": MAX_WALL_CLOCK_S,
    }


@pytest.mark.parametrize("campaign", ("bench-20261126", "bench-20261231-a1"))
def test_fresh_campaign_names_are_accepted(campaign):
    validate_lane(valid_plan(campaign))


def test_rejects_a_non_bench_campaign():
    with pytest.raises(ValueError, match="bench"):
        validate_lane(valid_plan("r8-observation-20261126"))


def test_rejects_a_short_minimum_sample_count():
    plan = valid_plan()
    plan["bench"]["minimum_samples"] = 3
    with pytest.raises(ValueError, match="n>=100"):
        validate_lane(plan)


def test_rejects_a_wrong_lane_or_workload():
    plan = valid_plan()
    plan["bench"]["workloads"] = ["gpu-echo"]
    with pytest.raises(ValueError, match="bench"):
        validate_lane(plan)


def test_rejects_retries():
    plan = valid_plan()
    plan["no_retries"] = False
    with pytest.raises(ValueError, match="bench"):
        validate_lane(plan)


def test_rejects_a_widened_wall_clock():
    plan = valid_plan()
    plan["max_wall_clock_s"] = MAX_WALL_CLOCK_S * 2
    with pytest.raises(ValueError, match="bench"):
        validate_lane(plan)


def test_rejects_extra_bench_keys():
    plan = valid_plan()
    plan["bench"]["extra"] = "unexpected"
    with pytest.raises(ValueError, match="bench"):
        validate_lane(plan)


def test_rejects_a_lane_without_the_recycle_workload():
    plan = valid_plan()
    plan["bench"]["workloads"] = ["bench-echo"]
    with pytest.raises(ValueError, match="bench"):
        validate_lane(plan)


def test_accepts_the_phase2_lane_with_its_own_workloads():
    plan = valid_plan()
    plan["bench"]["lane"] = "phase2"
    plan["bench"]["workloads"] = ["bench-llm", "bench-recycle", "bench-llm-recycle"]
    validate_lane(plan)
    plan["bench"]["workloads"] = ["bench-echo", "bench-recycle"]
    with pytest.raises(ValueError, match="bench"):
        validate_lane(plan)
