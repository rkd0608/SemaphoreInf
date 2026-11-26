"""Frozen workload order and envelope for the plan-23 Phase 1 benchmark campaign."""

import re

CAMPAIGN = "bench-20261126"
CAMPAIGN_NAME = re.compile(r"bench-[0-9]{8}(?:-[a-z0-9]+)?")
BENCH_WORKLOADS = ("bench-echo",)
MINIMUM_SAMPLES = 100
# shortcut: $20 is the R8 single-lane placeholder until the user pins the Phase 1 cost;
# confirm with the operator before the paid run (Q-012).
ENVELOPE_USD = 20
MAX_WALL_CLOCK_S = 4 * 3600


def validate_lane(plan):
    """Bind the benchmark lane: direct-vs-proxied echo, n>=100, one bounded attempt."""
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
        or plan.get("budget", {}).get("envelope_usd") != ENVELOPE_USD
        or plan.get("max_wall_clock_s") != MAX_WALL_CLOCK_S
    ):
        raise ValueError("bench requires one frozen direct-vs-proxied echo lane with n>=100")
