"""Plan 23 benchmark collector: direct-vs-proxied overhead and p50/p95/p99."""

import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from benchmark import direct_vs_proxied, write_benchmark


def test_direct_vs_proxied_reports_percentiles_and_overhead_delta():
    direct = list(range(100))
    proxied = [2 * value for value in direct]  # overhead grows with the value
    summary = direct_vs_proxied(direct, proxied)
    assert summary["direct_ms"]["n"] == 100
    assert summary["direct_ms"]["p50"] == 50
    assert summary["direct_ms"]["p95"] == 95
    assert summary["direct_ms"]["p99"] == 99
    assert summary["proxied_ms"]["p50"] == 100
    assert summary["proxied_ms"]["p95"] == 190
    assert summary["proxied_ms"]["p99"] == 198
    assert summary["overhead_ms"] == {"p50": 50, "p95": 95, "p99": 99}


def test_direct_vs_proxied_refuses_short_arms():
    with pytest.raises(ValueError, match="need >= 100"):
        direct_vs_proxied(list(range(99)), list(range(100)))
    with pytest.raises(ValueError, match="need >= 100"):
        direct_vs_proxied(list(range(100)), list(range(3)))


def test_direct_vs_proxied_refuses_missing_measurements():
    with pytest.raises(ValueError, match="no samples"):
        direct_vs_proxied([], list(range(100)))
    with pytest.raises(ValueError, match="no samples"):
        direct_vs_proxied(list(range(100)), [])
    with pytest.raises(ValueError, match="no samples"):
        direct_vs_proxied(None, list(range(100)))


def test_minimum_samples_must_be_positive():
    with pytest.raises(ValueError, match="at least 1"):
        direct_vs_proxied([1], [1], minimum_samples=0)


def test_minimum_samples_is_configurable():
    summary = direct_vs_proxied(list(range(5)), list(range(5)), minimum_samples=5)
    assert summary["direct_ms"]["n"] == 5
    assert summary["overhead_ms"]["p50"] == 0


def test_write_benchmark_is_a_distinct_json_file(tmp_path):
    summary = direct_vs_proxied(list(range(100)), list(range(100)))
    path = tmp_path / "benchmark.json"
    write_benchmark(path, summary)
    assert json.loads(path.read_text())["overhead_ms"]["p50"] == 0
    assert not (tmp_path / "result.json").exists()
