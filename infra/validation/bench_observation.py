"""Frozen workload order and envelope for the plan-23 Phase 1 benchmark campaign."""

import re

CAMPAIGN = "bench-20261126"
CAMPAIGN_NAME = re.compile(r"bench-[0-9]{8}(?:-[a-z0-9]+)?")
BENCH_WORKLOADS = ("bench-echo",)
MINIMUM_SAMPLES = 100
# The platform bounds an H100 suite to two hours (staging_w0.validate); the bench plan
# must respect that ceiling.
MAX_WALL_CLOCK_S = 2 * 3600


def validate_lane(plan):
    """Bind the benchmark lane: direct-vs-proxied echo, n>=100, one bounded attempt.

    The cost envelope is deliberately not checked: per the user (2026-11-25) the
    envelope is recorded for accounting but never gates a run.
    """
    identity = (plan.get("bench") or {}).get("campaign")
    if (
        not isinstance(identity, str)
        or not CAMPAIGN_NAME.fullmatch(identity)
        or plan.get("bench")
        != {
            "campaign": identity,
            "lane": "bench-echo",
            "workloads": list(BENCH_WORKLOADS),
            "minimum_samples": MINIMUM_SAMPLES,
        }
        or plan.get("maximum_attempts") != 1
        or plan.get("no_retries") is not True
        or plan.get("max_wall_clock_s") != MAX_WALL_CLOCK_S
    ):
        raise ValueError("bench requires one frozen direct-vs-proxied echo lane with n>=100")
