"""Frozen workload order and envelope for the plan-23 Phase 1 benchmark campaign."""

import re

CAMPAIGN = "bench-20261126"
CAMPAIGN_NAME = re.compile(r"bench-[0-9]{8}(?:-[a-z0-9]+)?")
# A lane is one campaign's ordered workloads; each dials one raw container (its mode).
BENCH_LANES = {
    # Phase 1: direct-vs-proxied echo overhead, then hang-up -> admitted under restart recycle.
    "phase1": ("bench-echo", "bench-recycle"),
    # Phase 2: LLM TTFT/tokens-s vs raw vLLM, echo recycle, and the vLLM restart (weights
    # present cold start). Only bench-llm dials the raw container.
    "phase2": ("bench-llm", "bench-recycle", "bench-llm-recycle"),
}
BENCH_WORKLOADS = BENCH_LANES["phase1"]
# The raw container's scheme per lane: wss echo (phase 1) or https vLLM (phase 2).
RAW_SCHEMES = {"phase1": ("wss://",), "phase2": ("https://",)}
MINIMUM_SAMPLES = 100
# The platform bounds a W0 suite to four hours and an H100 one to two (staging_w0.validate).
# The bench runs on L40S, and Phase 2's three workloads (two 1 GB weights uploads, 120 paired
# streams, 30 vLLM restarts) can pass two hours: a window that ends mid-workload fails it
# even on a kept stack, so the lane takes the full four.
MAX_WALL_CLOCK_S = 4 * 3600


def validate_lane(plan):
    """Bind one benchmark lane (phase1 or phase2) to its exact workloads and one bounded attempt.

    The cost envelope is deliberately not checked: per the user (2026-11-25) the
    envelope is recorded for accounting but never gates a run.
    """
    bench = plan.get("bench") or {}
    identity, lane = bench.get("campaign"), bench.get("lane")
    if (
        not isinstance(identity, str)
        or not CAMPAIGN_NAME.fullmatch(identity)
        or lane not in BENCH_LANES
        or bench
        != {
            "campaign": identity,
            "lane": lane,
            "workloads": list(BENCH_LANES[lane]),
            "minimum_samples": MINIMUM_SAMPLES,
        }
        or plan.get("maximum_attempts") != 1
        or plan.get("no_retries") is not True
        or plan.get("max_wall_clock_s") != MAX_WALL_CLOCK_S
    ):
        raise ValueError(
            "bench requires one frozen phase1/phase2 lane, its exact workloads and n>=100"
        )
