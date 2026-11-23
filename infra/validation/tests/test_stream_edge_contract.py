"""The staging stream edge implements the same public gateway boundary as local runs."""

import fnmatch
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]


def test_staging_session_rules_preserve_priorities_and_fit_alb_limits():
    source = (ROOT / "infra/terraform/staging/edge.tf").read_text()
    block = source.split('resource "aws_lb_listener_rule" "sessions" {', 1)[1].split(
        '\nresource "', 1
    )[0]
    rules = {
        name: (int(priority), json.loads(paths))
        for name, priority, paths in re.findall(
            r"(\w+)\s*=\s*\{\s*priority\s*=\s*(\d+)\s*paths\s*=\s*(\[.*?\])\s*\}", block, re.S
        )
    }
    assert {name: value[0] for name, value in rules.items()} == {
        "websocket": 10,
        "webrtc": 11,
        "http_stream": 12,
    }
    assert "priority     = each.value.priority" in block
    assert "values = each.value.paths" in block
    assert 'target_group_arn = aws_lb_target_group.service["public-gateway"].arn' in block
    for _, paths in rules.values():
        assert len(paths) <= 3
        assert sum(path.count("*") + path.count("?") for path in paths) <= 5
    patterns = rules["http_stream"][1]

    def matches(path):
        return any(fnmatch.fnmatchcase(path, pattern) for pattern in patterns)

    assert matches("/v1/apps/echo/stream")
    assert matches("/v1/apps/echo/stream/v1/completions")
    assert not matches("/v1/apps/echo/streams")
    assert not matches("/v1/orgs/o/apps/echo")
