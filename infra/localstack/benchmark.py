"""Plan 23 benchmark collector: direct-vs-proxied echo overhead and p50/p95/p99.

The moat claim is orchestration overhead, measured as the delta between the same
worker reached directly and reached through the gateway. Distribution capture is
n >= minimum_samples -> p50/p95/p99, written to benchmark.json, distinct from the
qualification result.json.
"""

from __future__ import annotations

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
