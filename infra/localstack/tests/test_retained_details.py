"""Declared native inventory refuses partial pages and preserves version markers."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from retained_details import collect_declared_aws


def fake_runner(fault=""):
    calls = []

    def aws(*args, **_):
        calls.append(args)
        if args[1] == "describe-db-instances":
            return json.dumps(
                {"DBInstances": [{"DBInstanceIdentifier": "db", "Status": "available"}]}
            )
        if args[1] == "describe-db-snapshots":
            return json.dumps({"DBSnapshots": []})
        if args[1] == "describe-load-balancers":
            return json.dumps({"LoadBalancers": [{"LoadBalancerArn": "arn:lb"}]})
        if args[1] == "describe-images":
            return json.dumps({"imageDetails": []})
        if args[1] == "list-object-versions":
            if fault == "denied":
                raise RuntimeError("AccessDenied: ListBucketVersions")
            if "--key-marker" not in args or fault == "repeat":
                return json.dumps(
                    {
                        "Versions": [{"Key": "key", "VersionId": "one", "Size": 123}],
                        "IsTruncated": True,
                        "NextKeyMarker": "key",
                        "NextVersionIdMarker": "one",
                    }
                )
            assert args[args.index("--version-id-marker") + 1] == "one"
            return json.dumps(
                {"DeleteMarkers": [{"Key": "key", "VersionId": "two"}], "IsTruncated": False}
            )
        raise AssertionError(args)

    run = SimpleNamespace(
        aws=aws,
        outputs={
            "retained_inventory_scope": {
                "database_identifier": "db",
                "artifact_bucket": "bucket",
                "fixture_repository": "fixtures",
                "load_balancer_arns": ["arn:lb"],
            }
        },
    )
    return run, calls


def test_all_declared_pages_and_s3_version_markers_are_preserved():
    run, calls = fake_runner()
    raw = {}
    categories, errors, gaps = collect_declared_aws(
        run, lambda k, v: raw.update({k: v}), lambda: 30
    )
    assert not errors and gaps
    assert all(c["pages_complete"] for c in categories.values())
    assert categories["declared_artifact_versions"]["versions"][0]["Size"] == 123
    assert categories["declared_artifact_versions"]["delete_markers"][0]["VersionId"] == "two"
    assert len([c for c in calls if c[0] == "s3api"]) == 2
    assert raw["declared_database-0"]["DBInstances"][0]["Status"] == "available"


@pytest.mark.parametrize("fault", ["repeat", "denied"])
def test_partial_or_denied_version_inventory_is_never_complete(fault):
    run, _ = fake_runner(fault)
    categories, errors, _ = collect_declared_aws(run, lambda *_: None, lambda: 30)
    assert errors and not categories["declared_artifact_versions"]["pages_complete"]
    if fault == "denied":
        assert errors[0]["error"] == "AccessDenied: ListBucketVersions"


def test_absent_lookup_scope_remains_an_explicit_gap():
    categories, errors, gaps = collect_declared_aws(SimpleNamespace(outputs={}), None, None)
    assert not categories and not errors and gaps


@pytest.mark.parametrize("fault", ["", "repeat", "denied"])
def test_dynamic_registry_scans_all_pages_and_saves_only_this_runs_records(fault):
    run, _ = fake_runner()
    account, region = "111122223333", "us-east-1"
    run.run_id, run.region, run.inputs = "s5-test", region, {"account_id": account}
    scope = run.outputs["retained_inventory_scope"]
    scope["app_registry_prefix"] = "s5-test-sema"
    target = "s5-test-sema/org_demo/app"
    previous = run.aws

    def aws(*args, **kwargs):
        if args[1] == "describe-repositories":
            assert args[args.index("--registry-id") + 1] == account
            if "--starting-token" not in args or fault == "repeat":
                return json.dumps(
                    {
                        "repositories": [{"repositoryName": "s5-test-sema-neighbor/org/app"}],
                        "NextToken": "page-2",
                    }
                )
            assert args[args.index("--starting-token") + 1] == "page-2"
            return json.dumps(
                {
                    "repositories": [
                        {
                            "repositoryName": target,
                            "registryId": account,
                            "repositoryArn": f"arn:aws:ecr:{region}:{account}:repository/{target}",
                            "imageTagMutability": "IMMUTABLE",
                        }
                    ]
                }
            )
        if args[1] == "describe-images" and target in args:
            assert "tagStatus=ANY,imageStatus=ANY" in args
            if fault == "denied":
                raise RuntimeError("AccessDenied: DescribeImages")
            return json.dumps(
                {
                    "imageDetails": [
                        {"repositoryName": target, "registryId": account, "imageStatus": "ARCHIVED"}
                    ]
                }
            )
        return previous(*args, **kwargs)

    run.aws = aws
    raw = {}
    categories, errors, gaps = collect_declared_aws(
        run, lambda key, value: raw.update({key: value}), lambda: 30
    )
    assert raw["declared_app_repositories-0"]["repositories"] == []
    assert all("namespace" not in gap for gap in gaps)
    if fault == "repeat":
        assert errors and not categories["declared_app_repositories"]["pages_complete"]
        return
    assert (
        categories["declared_app_repositories"]["records"][0]["imageTagMutability"] == "IMMUTABLE"
    )
    images = categories["declared_app_images-0"]
    if fault == "denied":
        assert errors and not images["pages_complete"]
    else:
        assert not errors and images["records"][0]["imageStatus"] == "ARCHIVED"


def test_native_declared_identity_cannot_silently_disappear():
    run, _ = fake_runner()
    original = run.aws
    run.aws = (
        lambda *a, **kw: '{"DBInstances":[]}'
        if a[1] == "describe-db-instances"
        else original(*a, **kw)
    )
    categories, errors, _ = collect_declared_aws(run, lambda *_: None, lambda: 30)
    assert errors and not categories["declared_database"]["pages_complete"]
