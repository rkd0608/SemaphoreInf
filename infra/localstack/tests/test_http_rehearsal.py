"""The HTTP rehearsal must route streaming traffic and reject a clean zero-output run."""

import json
import re
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))
import workloads  # noqa: E402


def test_local_edge_routes_http_streams_and_leaves_org_api_on_api():
    config = (HERE / "Caddyfile").read_text()
    pattern = re.search(r"@sessions path_regexp (.+)", config).group(1)
    for path in ("/v1/apps/a/stream", "/v1/apps/a/stream/v1/completions", "/v1/apps/a/sessions"):
        assert re.fullmatch(pattern, path)
    for path in ("/v1/orgs/o/apps/a", "/v1/apps/a/streams"):
        assert not re.fullmatch(pattern, path)


def test_http_load_keeps_the_apps_path(tmp_path):
    (tmp_path / "http_stream-spec.json").write_text('{"path":"/v1/generate"}')
    run = SimpleNamespace(
        kind="http_stream",
        fixture=None,
        app="stream",
        org="org",
        name="http-stream",
        dir=tmp_path,
        keys={"usage:read": "fixture", "sessions:mint": "fixture"},
        outcome={},
        stack=SimpleNamespace(
            assets=tmp_path,
            origin="https://api.test",
            boot_allowance_s=0,
            cli=lambda *a, **kw: None,
            cli_env=lambda **kw: kw,
        ),
    )
    workloads.Run.load(
        run, "load", sessions=6, concurrency=3, session_seconds=3, dial_timeout_s=180
    )
    body = json.loads((tmp_path / "load-workload.json").read_text())
    assert body["gateway_url"] == "https://api.test/v1/apps/stream/stream/v1/generate"


def test_failed_judgment_cannot_report_workload_complete(tmp_path, monkeypatch):
    result = {}
    run = SimpleNamespace(
        dir=tmp_path, release=lambda: None, failure_snapshot=lambda: {}, checkpoint=lambda: None
    )
    monkeypatch.setattr(workloads, "Run", lambda *a, **kw: run)
    monkeypatch.setitem(
        workloads.WORKLOADS,
        "http-stream",
        lambda _: result.update(checks={"output": {"pass": False}}),
    )
    stack = SimpleNamespace(sampler=lambda: None, reset_database_statistics=lambda: None)
    workloads.run_workload(
        SimpleNamespace(refresh=lambda: None), stack, "http-stream", result, attempt=1
    )
    assert result["status"] == "failed"
    assert "output" in result["error"]


@pytest.mark.parametrize(
    "outcome,received,healthy,passed",
    [
        ("ok", 12, 0.6, True),
        ("connect_error", 0, 0, False),
        ("ok", 1, 0, False),
        ("ok", 12, 0.01, False),
    ],
)
def test_http_rehearsal_requires_successful_streamed_output(
    tmp_path, monkeypatch, outcome, received, healthy, passed
):
    report = tmp_path / "load.json"
    report.write_text(
        json.dumps(
            {
                "sessions": [{"outcome": outcome, "received": received, "healthy_seconds": healthy}]
                * 6,
                "usage": {"matched": 6 if passed else 0, "clean": passed},
            }
        )
    )
    run = SimpleNamespace(
        outcome={"load_reports": [str(report)]},
        deploy=lambda **kw: None,
        begin=lambda: None,
        end=lambda: None,
        load=lambda *a, **kw: None,
    )
    monkeypatch.setattr(workloads, "settle_checks", lambda *a, **kw: None)
    workloads.http_stream(run)
    assert run.outcome["checks"]["all six HTTP sessions received streamed output"]["pass"] is passed
    assert (
        run.outcome["checks"]["all six HTTP sessions have matched settled usage"]["pass"] is passed
    )
