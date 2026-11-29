"""Plan 23 benchmark collector: direct-vs-proxied echo overhead and p50/p95/p99.

The moat claim is orchestration overhead, measured as the delta between the same
worker reached directly and reached through the gateway. Distribution capture is
n >= minimum_samples -> p50/p95/p99, written to benchmark.json, distinct from the
qualification result.json.
"""

from __future__ import annotations

import re
from datetime import datetime

from report import percentiles, write_observation

DEFAULT_MINIMUM_SAMPLES = 100


def require_minimum(distribution, *, arm, minimum_samples):
    """Refuse an arm that collected fewer than minimum_samples measurements."""
    if distribution is None:
        raise ValueError(f"benchmark {arm} arm collected no samples")
    if distribution["n"] < minimum_samples:
        raise ValueError(
            f"benchmark {arm} arm collected {distribution['n']} samples; need >= {minimum_samples}"
        )


def overhead_ms(direct, proxied):
    """Platform-added milliseconds: the proxied percentile minus the direct one."""
    return {q: round(proxied[q] - direct[q], 3) for q in ("p50", "p95", "p99")}


def rounded(distribution):
    """Round the measured quantiles to millisecond precision; the count stays exact."""
    return {key: (round(value, 3) if key != "n" else value) for key, value in distribution.items()}


def direct_vs_proxied(direct_ms, proxied_ms, *, minimum_samples=DEFAULT_MINIMUM_SAMPLES):
    """Compare the direct and through-gateway arms and return the overhead delta.

    Both arms must collect at least minimum_samples measurements; the overhead is
    the per-quantile difference (proxied minus direct).
    """
    if minimum_samples < 1:
        raise ValueError("benchmark minimum_samples must be at least 1")
    direct = percentiles(direct_ms or [])
    proxied = percentiles(proxied_ms or [])
    require_minimum(direct, arm="direct", minimum_samples=minimum_samples)
    require_minimum(proxied, arm="proxied", minimum_samples=minimum_samples)
    direct, proxied = rounded(direct), rounded(proxied)
    return {
        "direct_ms": direct,
        "proxied_ms": proxied,
        "overhead_ms": overhead_ms(direct, proxied),
        "minimum_samples": minimum_samples,
    }


def write_benchmark(path, summary):
    """Persist the distribution as benchmark.json, separate from result.json."""
    write_observation(path, summary)


def server_setup_ms(sessions):
    """Plan 24 A1: per gateway setup stage, the distribution across served sessions.

    The gateway reports the stages in a Server-Timing header only when it runs with
    --server-timing; the load client records them as server_setup_ms. None when absent.
    """
    stages = {}
    for session in sessions:
        if session.get("outcome") != "ok":
            continue
        for stage, value in (session.get("server_setup_ms") or {}).items():
            stages.setdefault(stage, []).append(value)
    return {stage: rounded(percentiles(values)) for stage, values in sorted(stages.items())} or None


def _instant(text):
    """A Go RFC 3339 timestamp (nanoseconds, Z) as an aware datetime."""
    match = re.fullmatch(r"(.+?)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)", text)
    if not match:
        raise ValueError(f"not an RFC 3339 timestamp: {text!r}")
    base, fraction, zone = match.groups()
    fraction = "." + (fraction or "0")[:6].ljust(6, "0")
    return datetime.fromisoformat(base + fraction + ("+00:00" if zone == "Z" else zone))


def recycle_steps_s(starts, *, since, until):
    """Plan 24 B1: where each recycle that began inside the window spent its seconds.

    starts maps replica -> recorded starts (GET /v1/worker-enrollment/{allocation}/starts).
    Returns per-step distributions plus ready (recycle begun -> replica ready) and
    admittable (-> gateway path probe passed), or None when no recycle began in the window.
    """
    steps, ready, admittable, recycles = {}, [], [], 0
    attempts = []
    for replica, replica_starts in (starts or {}).items():
        for start in replica_starts or []:
            if start.get("kind") != "recycle":
                continue
            if not since <= _instant(start["started_at"]) <= until:
                continue
            recycles += 1
            attempts.append({"replica_id": replica, **start})
            for step in start.get("steps") or []:
                if step.get("seconds") is not None:
                    steps.setdefault(step["name"], []).append(step["seconds"])
            ready.append(start.get("ready_seconds"))
            admittable.append(start.get("admittable_seconds"))
    if not recycles:
        return None
    return {
        "recycles": recycles,
        "attempts": attempts,
        "release_evidence_samples": sum(
            row.get("release_evidence") is not None for row in attempts
        ),
        "steps": {name: rounded(percentiles(values)) for name, values in sorted(steps.items())},
        "ready_s": _rounded_or_none(ready),
        "admittable_s": _rounded_or_none(admittable),
    }


def _rounded_or_none(values):
    distribution = percentiles(values)
    return rounded(distribution) if distribution else None
