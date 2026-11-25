"""Exercise the regional Nebius image quota gate without provisioning."""

import pytest
import seam_probe


@pytest.mark.parametrize(
    ("status", "expected", "usage"),
    [
        ({"usage": "5", "usage_state": "USAGE_STATE_USED"}, "fail", 5),
        ({"usage": "1", "usage_state": "USAGE_STATE_USED"}, "pass", 1),
        ({"usage_state": "USAGE_STATE_NOT_USED"}, "pass", 0),
        ({"usage_state": "USAGE_STATE_USED"}, "unverified", None),
    ],
)
def test_image_quota_uses_tenant_usage(monkeypatch, status, expected, usage):
    """Include sibling project usage and refuse missing nonzero usage."""

    def allowance(args):
        assert args == [
            "quotas",
            "quota-allowance",
            "get-by-name",
            "--parent-id",
            "tenant-example",
            "--name",
            "compute.image.count",
            "--region",
            "eu-north1",
        ]
        return {
            "spec": {"limit": "5", "region": "eu-north1"},
            "status": {"state": "STATE_ACTIVE", **status},
        }

    monkeypatch.setattr(seam_probe, "nebius_json", allowance)
    result = seam_probe.image_quota_headroom("tenant-example", "eu-north1")
    assert result["result"] == expected
    assert result.get("tenant_usage") == usage
