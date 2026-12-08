"""M0 timing evidence survives the standard report with honest coverage."""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from report import summarize_client


def test_standard_report_keeps_hops_and_counts_missing_measurements():
    result = summarize_client(
        {
            "sessions": [
                {"outcome": "ok", "server_setup_ms": {"admission": 0, "total": 2}},
                {"outcome": "ok", "server_setup_ms": {"admission": 2, "connect": 1, "total": 5}},
                {"outcome": "ok"},
                {"outcome": "refused", "server_setup_ms": {"admission": 999}},
            ]
        }
    )
    assert result["server_setup_ms"]["admission"]["n"] == 2
    assert result["server_setup_ms"]["admission"]["max"] == 2
    coverage = result["server_setup_coverage"]
    assert coverage["served"] == 3
    assert coverage["stages"]["admission"] == {"measured": 2, "missing": 1}
    assert coverage["stages"]["connect"] == {"measured": 1, "missing": 2}
    assert "tls" not in result["server_setup_ms"]


def test_invalid_and_foreign_stages_are_absent_not_fast_measurements():
    result = summarize_client(
        {
            "sessions": [
                {
                    "outcome": "ok",
                    "server_setup_ms": {
                        "admission": float("nan"),
                        "total": float("inf"),
                        "fence": -1,
                        "connect": True,
                        "tls": "2",
                        "ingress_check": 3_600_001,
                        "app": 10,
                    },
                },
            ]
        }
    )
    assert result["server_setup_ms"] is None
    assert all(
        v == {"measured": 0, "missing": 1}
        for v in result["server_setup_coverage"]["stages"].values()
    )
    empty = summarize_client({"sessions": []})
    assert empty["server_setup_ms"] is None
    assert empty["server_setup_coverage"]["served"] == 0
